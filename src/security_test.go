package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newTestServerWith(t *testing.T, mutate func(*ServerConfig)) (*App, *httptest.Server) {
	t.Helper()
	cfg := ServerConfig{DataDir: t.TempDir(), Token: "testtoken", MaxTaskAgeDays: 30, MaxOutputMB: 10}
	mutate(&cfg)
	store, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	app := newApp(cfg, store)
	srv := httptest.NewServer(app.routes())
	t.Cleanup(func() { srv.Close(); store.Close() })
	return app, srv
}

type testReq struct {
	method  string
	path    string
	body    string
	peer    string
	host    string
	headers map[string]string
	cookie  *http.Cookie
}

func (app *App) serveTest(q testReq) *httptest.ResponseRecorder {
	if q.method == "" {
		q.method = "GET"
	}
	r := httptest.NewRequest(q.method, q.path, strings.NewReader(q.body))
	if q.peer != "" {
		r.RemoteAddr = q.peer + ":40000"
		if strings.Contains(q.peer, ":") {
			r.RemoteAddr = "[" + q.peer + "]:40000"
		}
	}
	if q.host != "" {
		r.Host = q.host
	}
	for k, v := range q.headers {
		r.Header.Set(k, v)
	}
	if q.cookie != nil {
		r.AddCookie(q.cookie)
	}
	w := httptest.NewRecorder()
	app.routes().ServeHTTP(w, r)
	return w
}

func sessionCookie(t *testing.T, app *App) *http.Cookie {
	t.Helper()
	w := app.serveTest(testReq{method: "POST", path: "/api/login", body: `{"token":"testtoken"}`,
		peer: "192.0.2.50", headers: map[string]string{"Content-Type": "application/json"}})
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login: %d", w.Code)
	}
	return w.Result().Cookies()[0]
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func TestClientIPTrust(t *testing.T) {
	proxies, err := parseTrustedProxies("10.0.0.0/8, 192.0.2.2")
	if err != nil {
		t.Fatal(err)
	}
	app, _, _ := newTestServer(t)
	for _, tc := range []struct {
		name    string
		proxies bool
		peer    string
		xff     string
		want    string
	}{
		{"untrusted peer ignores the header", false, "192.0.2.50", "1.2.3.4", "192.0.2.50"},
		{"untrusted peer ignores a loopback claim", false, "192.0.2.50", "127.0.0.1", "192.0.2.50"},
		{"no header", false, "127.0.0.1", "", "127.0.0.1"},
		{"loopback proxy", false, "127.0.0.1", "192.0.2.77", "192.0.2.77"},
		{"ipv6 loopback proxy", false, "::1", "192.0.2.77", "192.0.2.77"},
		{"right-most hop wins over a forged left one", false, "127.0.0.1", "127.0.0.1, 192.0.2.77", "192.0.2.77"},
		{"lan proxy not trusted by default", false, "192.0.2.2", "1.2.3.4", "192.0.2.2"},
		{"configured proxy", true, "192.0.2.2", "1.2.3.4", "1.2.3.4"},
		{"skips trusted hops from the right", true, "10.0.0.2", "6.6.6.6, 192.0.2.9, 10.0.0.3", "192.0.2.9"},
		{"all hops trusted", true, "10.0.0.2", "10.0.0.9, 10.0.0.3", "10.0.0.9"},
		{"garbage hop stops the walk", true, "10.0.0.2", "1.2.3.4, nonsense, 10.0.0.3", "10.0.0.3"},
		{"garbage only", false, "127.0.0.1", "nonsense", "127.0.0.1"},
	} {
		app.cfg.TrustedProxies = nil
		if tc.proxies {
			app.cfg.TrustedProxies = proxies
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.peer + ":1234"
		if strings.Contains(tc.peer, ":") {
			r.RemoteAddr = "[" + tc.peer + "]:1234"
		}
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := app.clientIP(r); got != tc.want {
			t.Errorf("%s: clientIP = %q, want %q", tc.name, got, tc.want)
		}
	}

	if _, err := parseTrustedProxies("10.0.0.0/8,proxy.lan"); err == nil {
		t.Error("a host name in TRUSTED_PROXIES must be refused")
	}
	if p, err := parseTrustedProxies(""); err != nil || len(p) != 0 {
		t.Errorf("empty TRUSTED_PROXIES: %v %v", p, err)
	}
}

func TestForwardedProtoTrust(t *testing.T) {
	app, _, _ := newTestServer(t)
	login := func(peer string) *http.Cookie {
		w := app.serveTest(testReq{method: "POST", path: "/api/login", body: `{"token":"testtoken"}`, peer: peer,
			headers: map[string]string{"Content-Type": "application/json", "X-Forwarded-Proto": "https"}})
		if w.Code != 200 {
			t.Fatalf("login from %s: %d", peer, w.Code)
		}
		return w.Result().Cookies()[0]
	}
	if login("192.0.2.50").Secure {
		t.Error("X-Forwarded-Proto from an untrusted peer marked the cookie Secure")
	}
	c := login("127.0.0.1")
	if !c.Secure {
		t.Error("X-Forwarded-Proto from the loopback proxy ignored")
	}
	if c.SameSite != http.SameSiteStrictMode || !c.HttpOnly {
		t.Errorf("session cookie: SameSite=%v HttpOnly=%v", c.SameSite, c.HttpOnly)
	}

	w := app.serveTest(testReq{path: "/install.sh?token=testtoken&name=box", peer: "192.0.2.50", host: "192.0.2.2:7833",
		headers: map[string]string{"X-Forwarded-Proto": "https"}})
	if !strings.Contains(w.Body.String(), `URL="http://192.0.2.2:7833"`) {
		t.Error("installer trusted X-Forwarded-Proto from an untrusted peer")
	}
	w = app.serveTest(testReq{path: "/install.sh?token=testtoken&name=box", peer: "127.0.0.1", host: "hive.example.com",
		headers: map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-For": "192.0.2.50"}})
	if !strings.Contains(w.Body.String(), `URL="https://hive.example.com"`) {
		t.Error("installer behind the loopback proxy must use https")
	}
}

func TestTokenGuessThrottle(t *testing.T) {
	app, _, _ := newTestServer(t)
	now := time.Now()
	app.logins.now = func() time.Time { return now }
	cookie := sessionCookie(t, app)

	const attacker, bystander = "192.0.2.66", "192.0.2.67"
	guess := []testReq{
		{path: "/api/agents", headers: bearer("wrong")},
		{path: "/install.sh?token=wrong&name=x"},
		{path: "/install.ps1?token=wrong&name=x"},
		{method: "POST", path: "/api/login", body: `{"token":"wrong"}`, headers: map[string]string{"Content-Type": "application/json"}},
		{path: "/api/health", headers: bearer("wrong")},
	}
	for i := 0; i < tokenFailMax; i++ {
		q := guess[i%len(guess)]
		q.peer = attacker
		w := app.serveTest(q)
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d throttled before the limit", i+1)
		}
		if q.path != "/api/health" && w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d (%s): %d, want 401", i+1, q.path, w.Code)
		}
	}

	for _, q := range []testReq{
		{path: "/api/agents", headers: bearer("testtoken")},
		{path: "/api/agents", headers: bearer("wrong")},
		{path: "/install.sh?token=testtoken&name=x"},
		{path: "/install.ps1?token=testtoken&name=x"},
		{method: "POST", path: "/api/login", body: `{"token":"testtoken"}`, headers: map[string]string{"Content-Type": "application/json"}},
	} {
		q.peer = attacker
		w := app.serveTest(q)
		if w.Code != http.StatusTooManyRequests {
			t.Errorf("locked address, %s %s: %d, want 429", q.method, q.path, w.Code)
		}
		if w.Header().Get("Retry-After") == "" {
			t.Errorf("%s: no Retry-After", q.path)
		}
		if strings.Contains(w.Body.String(), "testtoken") {
			t.Errorf("%s: throttled reply leaks the token", q.path)
		}
	}

	if w := app.serveTest(testReq{path: "/api/agents", peer: attacker, cookie: cookie}); w.Code != 200 {
		t.Errorf("session cookie from the locked address: %d, want 200", w.Code)
	}
	if w := app.serveTest(testReq{path: "/api/health", peer: attacker}); w.Code != 200 {
		t.Errorf("health from the locked address: %d, want 200", w.Code)
	}
	if w := app.serveTest(testReq{path: "/api/agents", peer: attacker}); w.Code != http.StatusUnauthorized {
		t.Errorf("request without a token from the locked address: %d, want 401", w.Code)
	}
	if w := app.serveTest(testReq{path: "/api/agents", peer: bystander, headers: bearer("testtoken")}); w.Code != 200 {
		t.Errorf("another address during the lock: %d, want 200", w.Code)
	}

	now = now.Add(tokenLockFor + time.Second)
	if w := app.serveTest(testReq{path: "/api/agents", peer: attacker, headers: bearer("testtoken")}); w.Code != 200 {
		t.Errorf("after the lock period: %d, want 200", w.Code)
	}
}

func TestThrottleCountsOnlyFailuresInTheWindow(t *testing.T) {
	app, _, _ := newTestServer(t)
	now := time.Now()
	app.logins.now = func() time.Time { return now }
	const peer = "192.0.2.70"

	for i := 0; i < tokenFailMax*3; i++ {
		if w := app.serveTest(testReq{path: "/api/agents", peer: peer, headers: bearer("testtoken")}); w.Code != 200 {
			t.Fatalf("valid request %d: %d", i, w.Code)
		}
	}
	for i := 0; i < tokenFailMax-1; i++ {
		app.serveTest(testReq{path: "/api/agents", peer: peer, headers: bearer("wrong")})
	}
	now = now.Add(tokenFailWindow + time.Second)
	for i := 0; i < tokenFailMax-1; i++ {
		app.serveTest(testReq{path: "/api/agents", peer: peer, headers: bearer("wrong")})
	}
	if w := app.serveTest(testReq{path: "/api/agents", peer: peer, headers: bearer("testtoken")}); w.Code != 200 {
		t.Fatalf("failures spread over two windows locked the address: %d", w.Code)
	}
}

func TestThrottleBehindProxyKeysOnTheClient(t *testing.T) {
	app, _, _ := newTestServer(t)
	via := func(client, token string) int {
		h := bearer(token)
		h["X-Forwarded-For"] = client
		return app.serveTest(testReq{path: "/api/agents", peer: "127.0.0.1", headers: h}).Code
	}
	for i := 0; i < tokenFailMax; i++ {
		via("192.0.2.80", "wrong")
	}
	if code := via("192.0.2.80", "testtoken"); code != http.StatusTooManyRequests {
		t.Errorf("guessing client behind the proxy: %d, want 429", code)
	}
	if code := via("192.0.2.81", "testtoken"); code != 200 {
		t.Errorf("another client behind the same proxy: %d, want 200", code)
	}
	if w := app.serveTest(testReq{path: "/api/agents", peer: "127.0.0.1", headers: bearer("testtoken")}); w.Code != 200 {
		t.Errorf("a local caller: %d, want 200", w.Code)
	}
}

func TestLimiterMemoryIsBounded(t *testing.T) {
	l := newLoginLimiter(tokenFailMax, tokenFailWindow, tokenLockFor)
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := 0; i < tokenLimiterKeys*2; i++ {
		l.fail(fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255))
		now = now.Add(time.Millisecond)
	}
	if got := l.size(); got > tokenLimiterKeys {
		t.Fatalf("limiter holds %d entries, cap is %d", got, tokenLimiterKeys)
	}

	l = newLoginLimiter(3, time.Minute, time.Minute)
	for _, ip := range []string{"2001:db8:1:2::1", "2001:db8:1:2::2", "2001:db8:1:2:ffff::3"} {
		l.fail(ip)
	}
	if l.lockedFor("2001:db8:1:2::99") == 0 {
		t.Error("addresses in one IPv6 /64 must share a counter")
	}
	if l.lockedFor("2001:db8:1:3::1") != 0 {
		t.Error("another /64 must not be locked")
	}
	if l.size() != 1 {
		t.Errorf("entries for one /64: %d, want 1", l.size())
	}
}

func TestCrossSiteRequestsRefused(t *testing.T) {
	app, _, _ := newTestServer(t)
	cookie := sessionCookie(t, app)
	const task = `{"prompt":"echo hi","runner":"shell"}`
	submit := func(host string, headers map[string]string, c *http.Cookie) int {
		if headers == nil {
			headers = map[string]string{}
		}
		headers["Content-Type"] = "application/json"
		return app.serveTest(testReq{method: "POST", path: "/api/tasks", body: task, peer: "192.0.2.50",
			host: host, headers: headers, cookie: c}).Code
	}

	for _, tc := range []struct {
		name    string
		host    string
		headers map[string]string
		want    int
	}{
		{"same origin, direct", "192.0.2.2:7833", map[string]string{"Origin": "http://192.0.2.2:7833"}, 201},
		{"same origin, via the proxy", "hive.example.com", map[string]string{"Origin": "https://hive.example.com"}, 201},
		{"same origin, explicit default port", "hive.example.com", map[string]string{"Origin": "https://hive.example.com:443"}, 201},
		{"same origin, host case", "Hive.Example.com", map[string]string{"Origin": "https://hive.example.com"}, 201},
		{"same origin, ipv6", "[fd00::2]:7833", map[string]string{"Origin": "http://[fd00::2]:7833"}, 201},
		{"no origin, fetch metadata same-origin", "192.0.2.2:7833", map[string]string{"Sec-Fetch-Site": "same-origin"}, 201},
		{"no origin, user-initiated", "192.0.2.2:7833", map[string]string{"Sec-Fetch-Site": "none"}, 201},
		{"foreign origin", "192.0.2.2:7833", map[string]string{"Origin": "https://evil.example"}, 403},
		{"same host, other port", "192.0.2.2:7833", map[string]string{"Origin": "http://192.0.2.2:8080"}, 403},
		{"sibling subdomain", "hive.example.com", map[string]string{"Origin": "https://other.example.com"}, 403},
		{"origin null", "192.0.2.2:7833", map[string]string{"Origin": "null"}, 403},
		{"foreign origin with friendly fetch metadata", "192.0.2.2:7833", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "same-origin"}, 403},
		{"no origin, cross-site", "192.0.2.2:7833", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"no origin, same-site", "192.0.2.2:7833", map[string]string{"Sec-Fetch-Site": "same-site"}, 403},
		{"no origin, no fetch metadata", "192.0.2.2:7833", nil, 403},
	} {
		if got := submit(tc.host, tc.headers, cookie); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}

	h := bearer("testtoken")
	h["Origin"] = "https://evil.example"
	if got := submit("192.0.2.2:7833", h, nil); got != 201 {
		t.Errorf("Bearer request with a foreign Origin: %d, want 201", got)
	}
	if got := submit("192.0.2.2:7833", bearer("testtoken"), nil); got != 201 {
		t.Errorf("Bearer request without Origin: %d, want 201", got)
	}

	foreign := map[string]string{"Origin": "https://evil.example"}
	if w := app.serveTest(testReq{path: "/api/agents", peer: "192.0.2.50", headers: foreign, cookie: cookie}); w.Code != 200 {
		t.Errorf("cookie GET with a foreign Origin: %d, want 200", w.Code)
	}
	for _, q := range []testReq{
		{method: "DELETE", path: "/api/agents/nobody"},
		{method: "PUT", path: "/api/agents/nobody/modules/fake", body: `{}`},
		{method: "PATCH", path: "/api/schedules/nobody", body: `{}`},
		{method: "POST", path: "/api/logout"},
		{method: "POST", path: "/api/update"},
	} {
		q.peer, q.headers, q.cookie = "192.0.2.50", foreign, cookie
		if w := app.serveTest(q); w.Code != http.StatusForbidden {
			t.Errorf("cross-site %s %s: %d, want 403", q.method, q.path, w.Code)
		}
	}
	w := app.serveTest(testReq{method: "POST", path: "/api/logout", peer: "192.0.2.50", host: "192.0.2.2:7833",
		headers: map[string]string{"Origin": "http://192.0.2.2:7833"}, cookie: cookie})
	if w.Code != 200 {
		t.Errorf("same-origin logout: %d, want 200", w.Code)
	}
}

func TestAllowedHosts(t *testing.T) {
	app, _, _ := newTestServer(t)
	get := func(host string) int {
		return app.serveTest(testReq{path: "/api/health", peer: "192.0.2.50", host: host}).Code
	}
	for _, host := range []string{"evil.example", "hive.example.com", "192.0.2.2:7833"} {
		if code := get(host); code != 200 {
			t.Errorf("ALLOWED_HOSTS unset, Host %q: %d, want 200", host, code)
		}
	}

	hosts, err := parseAllowedHosts("Hive.Example.com, hivemind-host")
	if err != nil {
		t.Fatal(err)
	}
	app.cfg.AllowedHosts = hosts
	for host, want := range map[string]int{
		"hive.example.com":      200,
		"HIVE.example.com":      200,
		"hive.example.com.":     200,
		"hive.example.com:443":  200,
		"hivemind-host:7833":    200,
		"192.0.2.2:7833":        200,
		"192.0.2.2":             200,
		"[fd00::2]:7833":        200,
		"localhost:7833":        200,
		"127.0.0.1:7833":        200,
		"evil.example":          421,
		"evil.example:7833":     421,
		"hive.example.com.evil": 421,
		"xhive.example.com":     421,
	} {
		if code := get(host); code != want {
			t.Errorf("Host %q: %d, want %d", host, code, want)
		}
	}
	w := app.serveTest(testReq{path: "/api/agents", peer: "192.0.2.50", host: "evil.example", headers: bearer("testtoken")})
	if w.Code != http.StatusMisdirectedRequest {
		t.Errorf("authenticated request for a foreign host: %d, want 421", w.Code)
	}

	for _, bad := range []string{"hive.example.com:7833", "http://hive", "a b"} {
		if _, err := parseAllowedHosts(bad); err == nil {
			t.Errorf("ALLOWED_HOSTS %q accepted", bad)
		}
	}
}

func TestHealthVersionVisibility(t *testing.T) {
	app, _, _ := newTestServer(t)
	cookie := sessionCookie(t, app)
	for _, tc := range []struct {
		name        string
		q           testReq
		wantVersion bool
	}{
		{"lan, anonymous", testReq{peer: "192.0.2.50"}, false},
		{"lan, forged forwarded-for", testReq{peer: "192.0.2.50", headers: map[string]string{"X-Forwarded-For": "127.0.0.1"}}, false},
		{"lan, wrong token", testReq{peer: "192.0.2.50", headers: bearer("wrong")}, false},
		{"lan, bearer", testReq{peer: "192.0.2.50", headers: bearer("testtoken")}, true},
		{"lan, cookie", testReq{peer: "192.0.2.50", cookie: cookie}, true},
		{"loopback", testReq{peer: "127.0.0.1"}, true},
		{"ipv6 loopback", testReq{peer: "::1"}, true},
		{"through the proxy, anonymous", testReq{peer: "127.0.0.1", headers: map[string]string{"X-Forwarded-For": "192.0.2.50"}}, false},
	} {
		tc.q.path = "/api/health"
		w := app.serveTest(tc.q)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, `"ok":true`) {
			t.Errorf("%s: %d %s", tc.name, w.Code, body)
		}
		if got := strings.Contains(body, `"version"`); got != tc.wantVersion {
			t.Errorf("%s: version present = %v, want %v (%s)", tc.name, got, tc.wantVersion, body)
		}
	}
}

func TestServerTokenChecks(t *testing.T) {
	for token, want := range map[string][2]bool{
		"":                         {true, false},
		"change-me":                {true, false},
		"tiny5":                    {false, true},
		"fifteen-chars-x":          {false, true},
		"sixteen-chars-xx":         {false, false},
		"a-long-random-secret-123": {false, false},
	} {
		fatal, warning := checkServerToken(token)
		if (fatal != "") != want[0] || (warning != "") != want[1] {
			t.Errorf("token of %d chars: fatal=%q warning=%q", len(token), fatal, warning)
		}
		if token != "" && token != placeholderToken && (strings.Contains(fatal, token) || strings.Contains(warning, token)) {
			t.Errorf("message for a %d-char token contains the token", len(token))
		}
	}
}

func TestHTTPServerSettings(t *testing.T) {
	srv := newHTTPServer(ServerConfig{Port: "7833"}, http.NotFoundHandler())
	if srv.Addr != ":7833" {
		t.Errorf("default Addr = %q, want :7833", srv.Addr)
	}
	if srv.ReadHeaderTimeout <= 0 || srv.IdleTimeout <= 0 || srv.MaxHeaderBytes <= 0 {
		t.Errorf("timeouts/limits unset: %+v", srv)
	}
	if srv.WriteTimeout != 0 || srv.ReadTimeout != 0 {
		t.Error("a write or read timeout would cut SSE streams and binary transfers")
	}
	if got := newHTTPServer(ServerConfig{Port: "7833", BindAddr: "127.0.0.1"}, nil).Addr; got != "127.0.0.1:7833" {
		t.Errorf("BIND_ADDR Addr = %q", got)
	}
	if got := newHTTPServer(ServerConfig{Port: "7833", BindAddr: "fd00::2"}, nil).Addr; got != "[fd00::2]:7833" {
		t.Errorf("IPv6 BIND_ADDR Addr = %q", got)
	}
}

func TestInstallScriptRejectsUnsafeHost(t *testing.T) {
	app, _, _ := newTestServer(t)
	for host, want := range map[string]int{
		"192.0.2.2:7833":         200,
		"hive.example.com":       200,
		"hivemind-host:7833":     200,
		"[fd00::2]:7833":         200,
		`evil";id;":7833`:        400,
		"host$(id)":              400,
		"host`id`":               400,
		"a b":                    400,
		"host:port":              400,
		"host/path":              400,
		"user@host":              400,
		"-leading.example":       400,
		"host:7833:1":            400,
		"host\\x":                400,
		"$env:USERPROFILE":       400,
		"host'x":                 400,
		strings.Repeat("a", 300): 400,
		"[fd00::2%25eth0]:7833":  400,
		"host;rm -rf ~":          400,
		"host|sh":                400,
		"host&x":                 400,
	} {
		for _, script := range []string{"/install.sh", "/install.ps1"} {
			w := app.serveTest(testReq{path: script + "?token=testtoken&name=box", peer: "192.0.2.50", host: host})
			if w.Code != want {
				t.Errorf("%s with Host %q: %d, want %d", script, host, w.Code, want)
			}
			if w.Code != 200 && strings.Contains(w.Body.String(), "testtoken") {
				t.Errorf("%s with Host %q: refusal leaks the token", script, host)
			}
		}
	}
}

func TestInstallScriptRejectsShellMetacharacters(t *testing.T) {
	_, srv, _ := newTestServer(t)
	for _, param := range []string{"name", "account", "tags", "accept", "uninstall", "upgrade", "modules"} {
		for _, bad := range []string{`x";id;"`, "$(id)", "`id`", "a b", "a'b", "a\\b", "a;b", "a|b", "a&b", "a>b", "a\nb", "$HOME", "a{b}"} {
			for _, script := range []string{"/install.sh", "/install.ps1"} {
				u := srv.URL + script + "?token=testtoken&" + param + "=" + urlQueryEscape(bad)
				if param != "name" {
					u += "&name=box"
				}
				if code, body := get(t, u, nil); code != 400 || strings.Contains(body, "testtoken") {
					t.Errorf("%s %s=%q: %d, want 400 without the token", script, param, bad, code)
				}
			}
		}
	}
}

func urlQueryEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		fmt.Fprintf(&b, "%%%02X", s[i])
	}
	return b.String()
}

func TestInstallScriptEmbedsAnAwkwardTokenSafely(t *testing.T) {
	const token = `it's "$(touch pwned)" ` + "`id`" + ` \n $HOME ; | & end\`
	_, srv := newTestServerWith(t, func(cfg *ServerConfig) { cfg.Token = token })

	code, body := get(t, srv.URL+"/install.sh?name=box&token="+urlQueryEscape(token), nil)
	if code != 200 {
		t.Fatalf("install.sh: %d", code)
	}
	var line string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "TOKEN=") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("no TOKEN= line in install.sh")
	}
	if runtime.GOOS != "windows" {
		cmd := exec.Command("sh", "-c", line+"\nprintf '%s' \"$TOKEN\"")
		cmd.Dir = t.TempDir()
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("sh: %v", err)
		}
		if string(out) != token {
			t.Errorf("token after the shell read it:\n got %q\nwant %q", out, token)
		}
	}

	code, body = get(t, srv.URL+"/install.ps1?name=box&token="+urlQueryEscape(token), nil)
	if code != 200 {
		t.Fatalf("install.ps1: %d", code)
	}
	want := "$Token = '" + strings.ReplaceAll(token, "'", "''") + "'"
	if !strings.Contains(body, want+"\n") && !strings.Contains(body, want+"\r\n") {
		t.Errorf("install.ps1 token line is not a single-quoted literal with doubled quotes")
	}
	if got := psSingleQuoted("a\u2019b"); got != "a\u2019\u2019b" {
		t.Errorf("typographic quote not doubled for PowerShell: %q", got)
	}

	_, bad := newTestServerWith(t, func(cfg *ServerConfig) { cfg.Token = "two\nlines-of-token-text" })
	if code, _ := get(t, bad.URL+"/install.sh?name=box&token="+urlQueryEscape("two\nlines-of-token-text"), nil); code != 500 {
		t.Errorf("token with a newline: %d, want 500", code)
	}
}
