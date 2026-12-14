package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGuard(t *testing.T) {
	names := map[string]bool{"localhost": true, "tower": true, "tower.local": true}
	for _, c := range []struct {
		host string
		ok   bool
	}{
		{"10.0.0.2:7890", true}, {"127.0.0.1:7890", true}, {"[::1]:7890", true},
		{"tower:7890", true}, {"TOWER.local", true}, {"tower.tail1234.ts.net", true},
		{"evil.example.com", false}, {"tower.evil.com", false}, {"towerx.local", false},
	} {
		if got := allowedHost(c.host, names); got != c.ok {
			t.Errorf("allowedHost(%q) = %v", c.host, got)
		}
	}

	h := guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := func(method, ctype, origin string) int {
		r := httptest.NewRequest(method, "http://10.0.0.2:7890/api/x", strings.NewReader("{}"))
		if ctype != "" {
			r.Header.Set("Content-Type", ctype)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := req("POST", "application/json", "http://10.0.0.2:7890"); c != 200 {
		t.Errorf("same-origin POST: %d", c)
	}
	if c := req("POST", "application/json", ""); c != 200 {
		t.Errorf("POST without Origin (proxy): %d", c)
	}
	if c := req("POST", "text/plain", ""); c != 415 {
		t.Errorf("form POST: %d", c)
	}
	if c := req("DELETE", "application/json", "http://evil.example.com"); c != 403 {
		t.Errorf("cross-site DELETE: %d", c)
	}
	if c := req("GET", "", "http://evil.example.com"); c != 200 {
		t.Errorf("GET: %d", c)
	}
}
