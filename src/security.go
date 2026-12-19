package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	placeholderToken = "change-me"
	minTokenLen      = 16
	maxHeaderBytes   = 64 << 10
)

type authState int

const (
	authNone authState = iota
	authDenied
	authThrottled
	authBearer
	authCookie
)

var hostNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, v := range splitCSV(raw) {
		if p, err := netip.ParsePrefix(v); err == nil {
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(v)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES: %q is not an IP address or CIDR", v)
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

func parseAllowedHosts(raw string) ([]string, error) {
	var out []string
	for _, v := range splitCSV(raw) {
		v = strings.ToLower(strings.TrimSuffix(v, "."))
		if !hostNameRe.MatchString(v) {
			return nil, fmt.Errorf("ALLOWED_HOSTS: %q is not a host name (give names without a port)", v)
		}
		out = append(out, v)
	}
	return out, nil
}

func checkServerToken(token string) (fatal, warning string) {
	switch {
	case token == "":
		return "HIVEMIND_TOKEN is not set — refusing to start an unprotected instance. " +
			"Set HIVEMIND_TOKEN to a shared secret.", ""
	case token == placeholderToken:
		return "HIVEMIND_TOKEN is still the placeholder from the deploy templates — refusing to start. " +
			"Set it to a long random secret (openssl rand -base64 24).", ""
	case len(token) < minTokenLen:
		return "", fmt.Sprintf("warning: HIVEMIND_TOKEN is shorter than %d characters — "+
			"use a long random secret (openssl rand -base64 24)", minTokenLen)
	}
	return "", ""
}

func peerIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func (app *App) trustedProxy(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsLoopback() {
		return true
	}
	for _, p := range app.cfg.TrustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func (app *App) clientIP(r *http.Request) string {
	ip := peerIP(r)
	if !app.trustedProxy(ip) {
		return ip
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		ip = addr.Unmap().String()
		if !app.trustedProxy(ip) {
			break
		}
	}
	return ip
}

func (app *App) secureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return app.trustedProxy(peerIP(r)) && r.Header.Get("X-Forwarded-Proto") == "https"
}

func (app *App) checkToken(r *http.Request, token string) authState {
	if token == "" {
		return authNone
	}
	ip := app.clientIP(r)
	if app.logins.lockedFor(ip) > 0 {
		return authThrottled
	}
	if !app.auth.Check(token) {
		if app.logins.fail(ip) {
			log.Printf("token checks from %s locked for %s after %d failures", ip, tokenLockFor, tokenFailMax)
		}
		return authDenied
	}
	return authBearer
}

func (app *App) identify(r *http.Request) authState {
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		if tok == "" {
			return authDenied
		}
		return app.checkToken(r, tok)
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return authNone
	}
	if !app.auth.valid(c.Value) {
		return authDenied
	}
	return authCookie
}

func (app *App) writeThrottled(w http.ResponseWriter, r *http.Request) {
	left := app.logins.lockedFor(app.clientIP(r))
	w.Header().Set("Retry-After", strconv.Itoa(int(left.Seconds())+1))
	http.Error(w, "too many failed token checks from this address, try again later", http.StatusTooManyRequests)
}

func stateChanging(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func hostPort(host, scheme string) (string, string) {
	name, port := host, ""
	if h, p, err := net.SplitHostPort(host); err == nil {
		name, port = h, p
	}
	name = strings.ToLower(strings.TrimSuffix(strings.Trim(name, "[]"), "."))
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return name, port
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		site := r.Header.Get("Sec-Fetch-Site")
		return site == "same-origin" || site == "none"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	originName, originPort := hostPort(u.Host, u.Scheme)
	name, port := hostPort(r.Host, u.Scheme)
	return originName == name && originPort == port
}

func (app *App) hostAllowed(host string) bool {
	if len(app.cfg.AllowedHosts) == 0 {
		return true
	}
	name, _ := hostPort(host, "")
	if name == "localhost" {
		return true
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return true
	}
	for _, h := range app.cfg.AllowedHosts {
		if h == name {
			return true
		}
	}
	return false
}

func (app *App) checkHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !app.hostAllowed(r.Host) {
			http.Error(w, "this host name is not served here (ALLOWED_HOSTS)", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func newHTTPServer(cfg ServerConfig, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              net.JoinHostPort(cfg.BindAddr, cfg.Port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}
