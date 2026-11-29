package main

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(t *testing.T, h http.Handler, path string, setup func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	if setup != nil {
		setup(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func deviceCookieFrom(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == deviceCookie {
			return c
		}
	}
	return nil
}

func TestHealthz(t *testing.T) {
	rec := get(t, testRoutes(t), "/healthz", nil)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "ok" {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	if deviceCookieFrom(rec) != nil {
		t.Error("health check should not set a device cookie")
	}
}

func TestIndexServed(t *testing.T) {
	rec := get(t, testRoutes(t), "/", nil)
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Voting will start soon") {
		t.Error("index page missing welcome text")
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q", got)
	}
}

func TestFirstVisitSetsCookie(t *testing.T) {
	rec := get(t, testRoutes(t), "/", nil)
	c := deviceCookieFrom(rec)
	if c == nil {
		t.Fatal("no device cookie on first visit")
	}
	if !validDeviceID(c.Value) {
		t.Errorf("cookie value %q is not a valid device ID", c.Value)
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Errorf("cookie attributes: HttpOnly=%v SameSite=%v Path=%q", c.HttpOnly, c.SameSite, c.Path)
	}
	if c.MaxAge < 300*24*3600 {
		t.Errorf("MaxAge = %d, want about a year", c.MaxAge)
	}
	if c.Secure {
		t.Error("cookie should not be Secure over plain HTTP")
	}
}

func TestReturningVisitKeepsCookie(t *testing.T) {
	id := newID()
	rec := get(t, testRoutes(t), "/", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: deviceCookie, Value: id})
	})
	if c := deviceCookieFrom(rec); c != nil {
		t.Errorf("returning visit got a new cookie %q", c.Value)
	}
}

func TestInvalidCookieReplaced(t *testing.T) {
	for _, bad := range []string{"", "short", "has spaces in it......", strings.Repeat("a", 23), "!!!!!!!!!!!!!!!!!!!!!!"} {
		rec := get(t, testRoutes(t), "/", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: deviceCookie, Value: bad})
		})
		c := deviceCookieFrom(rec)
		if c == nil || c.Value == bad || !validDeviceID(c.Value) {
			t.Errorf("cookie %q was not replaced with a valid one", bad)
		}
	}
}

func TestSecureCookieOverHTTPS(t *testing.T) {
	cases := map[string]func(*http.Request){
		"forwarded": func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") },
		"direct":    func(r *http.Request) { r.TLS = &tls.ConnectionState{} },
	}
	for name, setup := range cases {
		c := deviceCookieFrom(get(t, testRoutes(t), "/", setup))
		if c == nil || !c.Secure {
			t.Errorf("%s: cookie should be Secure", name)
		}
	}
}

func TestDeviceIDInHandler(t *testing.T) {
	var seen string
	h := withDevice(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = DeviceID(r)
	}))

	// New visitor: the handler sees the same ID that was set in the cookie.
	rec := get(t, h, "/", nil)
	c := deviceCookieFrom(rec)
	if c == nil || seen != c.Value {
		t.Fatalf("handler saw %q, cookie %v", seen, c)
	}

	// Returning visitor: the handler sees the ID from the cookie.
	id := newID()
	get(t, h, "/", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: deviceCookie, Value: id}) })
	if seen != id {
		t.Errorf("handler saw %q, want %q", seen, id)
	}
}

func TestDeviceIDsAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := newID()
		if !validDeviceID(id) {
			t.Fatalf("invalid ID %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate ID %q", id)
		}
		seen[id] = true
	}
}
