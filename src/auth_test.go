package main

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestBearerAuth(t *testing.T) {
	a := NewAuth("secret-token")

	r := httptest.NewRequest("GET", "/api/agents", nil)
	if a.authed(r) {
		t.Error("no credentials should not authenticate")
	}

	r.Header.Set("Authorization", "Bearer secret-token")
	if !a.authed(r) {
		t.Error("valid bearer token rejected")
	}

	r.Header.Set("Authorization", "Bearer wrong")
	if a.authed(r) {
		t.Error("wrong bearer token accepted")
	}

	r.Header.Set("Authorization", "secret-token") // missing Bearer prefix
	if a.authed(r) {
		t.Error("malformed authorization header accepted")
	}
}

func TestCookieAuth(t *testing.T) {
	a := NewAuth("secret-token")

	w := httptest.NewRecorder()
	a.issueCookie(w, false)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != cookieName {
		t.Fatalf("expected one %s cookie, got %+v", cookieName, cookies)
	}

	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(cookies[0])
	if !a.authed(r) {
		t.Error("valid cookie rejected")
	}

	// Tampered cookie.
	r2 := httptest.NewRequest("GET", "/", nil)
	bad := *cookies[0]
	bad.Value = bad.Value + "0"
	r2.AddCookie(&bad)
	if a.authed(r2) {
		t.Error("tampered cookie accepted")
	}

	// Expired token.
	expired := a.sign(time.Now().Add(-time.Hour).Unix())
	if a.valid(expired) {
		t.Error("expired token accepted")
	}

	// A different process (fresh secret) must reject the old cookie.
	b := NewAuth("secret-token")
	if b.valid(cookies[0].Value) {
		t.Error("cookie from another process's secret accepted")
	}
}
