package main

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// guard turns away requests that didn't come from snapmgr's own page:
//   - Host must be an IP address, localhost or this server's name, so a
//     web site can't reach the API by pointing its own name at this
//     server (DNS rebinding);
//   - changes (anything but GET/HEAD) need Content-Type application/json,
//     which a plain HTML form can't send, and an Origin, if the browser
//     sends one, matching Host;
//   - pages can't be framed by other sites.
func guard(next http.Handler) http.Handler {
	names := hostNames()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		if !allowedHost(r.Host, names) {
			http.Error(w, "unknown host name; open snapmgr by IP address or by this server's name", http.StatusMisdirectedRequest)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				http.Error(w, "changes must be sent as application/json", http.StatusUnsupportedMediaType)
				return
			}
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				if err != nil || !strings.EqualFold(u.Host, r.Host) {
					http.Error(w, "request from another site refused", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// hostNames is this server's name, lowercase, plus the usual LAN
// suffixes for it (tower, tower.local, tower.lan, ...).
func hostNames() map[string]bool {
	m := map[string]bool{"localhost": true}
	n, _ := os.Hostname()
	n = strings.ToLower(strings.SplitN(n, ".", 2)[0])
	if n == "" {
		return m
	}
	m[n] = true
	for _, s := range []string{"local", "lan", "home", "home.arpa", "localdomain", "internal"} {
		m[n+"."+s] = true
	}
	return m
}

func allowedHost(hostport string, names map[string]bool) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if net.ParseIP(host) != nil || names[host] {
		return true
	}
	// Tailscale MagicDNS: tower.<tailnet>.ts.net (names Tailscale controls).
	if first, rest, ok := strings.Cut(host, "."); ok && names[first] && strings.HasSuffix(rest, ".ts.net") {
		return true
	}
	return false
}
