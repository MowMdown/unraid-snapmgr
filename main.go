// Command snapmgr is a small local web server for viewing and managing
// btrfs and zfs filesystems, subvolumes/datasets, and snapshots -- built
// for use on Unraid, but not Unraid-specific.
package main

import (
	"crypto/subtle"
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"

	"snapmgr/internal/api"
)

//go:embed web/static
var staticFiles embed.FS

func main() {
	addr := flag.String("addr", ":7890", "address to listen on, e.g. :7890 or 127.0.0.1:7890")
	flag.Parse()

	token := os.Getenv("SNAPMGR_TOKEN")
	if token == "" {
		log.Println("WARNING: SNAPMGR_TOKEN is not set -- the API and UI are unauthenticated.")
		log.Println("This tool runs privileged btrfs/zfs commands; only expose it on a trusted network,")
		log.Println("or set SNAPMGR_TOKEN and pass ?token=... / Authorization: Bearer ... to protect it.")
	}

	webRoot, err := fs.Sub(staticFiles, "web/static")
	if err != nil {
		log.Fatalf("embed static files: %v", err)
	}

	mux := http.NewServeMux()
	// Only the API needs the token: it's the thing that actually runs
	// privileged btrfs/zfs commands. The static shell (index.html,
	// style.css, app.js) is always served openly -- if it weren't, the
	// browser's plain <link>/<script> requests for style.css and app.js
	// (which can't carry ?token=... or an Authorization header) would get
	// 401'd, leaving you with an unstyled, non-functional white page even
	// though you loaded the page with the right token.
	mux.Handle("/api/", withAuth(token, api.NewMux()))
	mux.Handle("/", http.FileServer(http.FS(webRoot)))

	handler := withLogging(mux)

	log.Printf("snapmgr listening on %s", *addr)
	if err := http.ListenAndServe(*addr, handler); err != nil {
		log.Fatal(err)
	}
}

// withAuth requires a matching bearer token (via Authorization header or
// ?token= query param, to keep it usable from a plain browser) on every
// request routed through it -- currently just /api/. It's a no-op when
// token is empty.
func withAuth(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := r.URL.Query().Get("token")
		if provided == "" {
			auth := r.Header.Get("Authorization")
			const prefix = "Bearer "
			if len(auth) > len(prefix) && auth[:len(prefix)] == prefix {
				provided = auth[len(prefix):]
			}
		}
		if subtle.ConstantTimeCompare([]byte(provided), []byte(token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, r.URL.Path)
		next.ServeHTTP(w, r)
	})
}
