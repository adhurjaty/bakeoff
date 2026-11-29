package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"regexp"
	"time"
)

// Every browser is identified by an anonymous, random device ID kept in a
// long-lived cookie. There is no login: the first request from a browser
// gets a new ID, and later requests carry it back.

const (
	deviceCookie    = "bakeoff_device"
	deviceCookieAge = 365 * 24 * time.Hour
)

// A device ID is 16 random bytes, base64url-encoded without padding.
var deviceIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)

type deviceKey struct{}

// newID returns 16 random bytes, base64url-encoded: used for device and
// ballot IDs.
func newID() string {
	b := make([]byte, 16)
	rand.Read(b) // never returns an error
	return base64.RawURLEncoding.EncodeToString(b)
}

func validDeviceID(id string) bool {
	return deviceIDPattern.MatchString(id)
}

// withDevice makes sure every request has a device ID. If the request has no
// valid cookie, it makes a new ID and sets the cookie on the response.
// Handlers read the ID with DeviceID.
func withDevice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := ""
		if c, err := r.Cookie(deviceCookie); err == nil && validDeviceID(c.Value) {
			id = c.Value
		} else {
			id = newID()
			http.SetCookie(w, &http.Cookie{
				Name:     deviceCookie,
				Value:    id,
				Path:     "/",
				MaxAge:   int(deviceCookieAge / time.Second),
				HttpOnly: true,
				Secure:   isHTTPS(r),
				SameSite: http.SameSiteLaxMode,
			})
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceKey{}, id)))
	})
}

// DeviceID returns the device ID that withDevice attached to the request,
// or "" if there is none.
func DeviceID(r *http.Request) string {
	id, _ := r.Context().Value(deviceKey{}).(string)
	return id
}

// isHTTPS reports whether the browser reached us over HTTPS. In production
// TLS ends at the Coolify proxy, which sets X-Forwarded-Proto.
func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}
