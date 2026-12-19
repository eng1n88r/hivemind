package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	cookieName = "hm_session"
	// Tokens are stateless, so logout can't revoke them server-side — expiry
	// and process restarts are the only invalidation.
	sessionMaxAge = 7 * 24 * time.Hour
)

// Auth gates everything behind one shared secret (HIVEMIND_TOKEN). Machines
// (agents, CLI) send it as a Bearer token; the dashboard exchanges it for a
// signed session cookie at /login. The cookie-signing secret is generated
// fresh on each process start, so restarting the server invalidates dashboard
// sessions (acceptable for a LAN tool) while Bearer auth is unaffected.
type Auth struct {
	token  string
	secret []byte
}

func NewAuth(token string) *Auth {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	return &Auth{token: token, secret: secret}
}

// Check reports whether the supplied token matches, in constant time.
func (a *Auth) Check(token string) bool {
	return subtle.ConstantTimeCompare([]byte(token), []byte(a.token)) == 1
}

// sign produces "<expiry>.<hmac>" for the given expiry unix timestamp.
func (a *Auth) sign(expiry int64) string {
	mac := hmac.New(sha256.New, a.secret)
	fmt.Fprintf(mac, "%d", expiry)
	return fmt.Sprintf("%d.%s", expiry, hex.EncodeToString(mac.Sum(nil)))
}

func (a *Auth) valid(token string) bool {
	exp, sig, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	expiry, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || time.Now().Unix() > expiry {
		return false
	}
	want := a.sign(expiry)
	_, wantSig, _ := strings.Cut(want, ".")
	return subtle.ConstantTimeCompare([]byte(sig), []byte(wantSig)) == 1
}

func (a *Auth) issueCookie(w http.ResponseWriter, secure bool) {
	expiry := time.Now().Add(sessionMaxAge).Unix()
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    a.sign(expiry),
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		Expires:  time.Unix(expiry, 0),
		MaxAge:   int(sessionMaxAge.Seconds()),
	})
}

func clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

// authed reports whether the request carries a valid Bearer token or cookie.
func (a *Auth) authed(r *http.Request) bool {
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return a.Check(tok)
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	return a.valid(c.Value)
}

// requireAuthPage guards an HTML page handler, redirecting to /login when unauthenticated.
func (app *App) requireAuthPage(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch app.identify(r) {
		case authBearer, authCookie:
			next(w, r)
		case authThrottled:
			app.writeThrottled(w, r)
		default:
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		}
	}
}

// requireAuth guards an API handler, returning 401 when unauthenticated.
// Accepts either a Bearer token (agents, CLI) or a session cookie (dashboard).
func (app *App) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch app.identify(r) {
		case authBearer:
			next(w, r)
		case authCookie:
			if stateChanging(r.Method) && !sameOrigin(r) {
				http.Error(w, "cross-site request refused", http.StatusForbidden)
				return
			}
			next(w, r)
		case authThrottled:
			app.writeThrottled(w, r)
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}
}
