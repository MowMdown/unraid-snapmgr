// Command snapmgr is a small local web server for viewing and managing
// btrfs and zfs filesystems, subvolumes/datasets, and snapshots -- built
// for use on Unraid, but not Unraid-specific.
package main

import (
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"snapmgr/internal/api"
	"snapmgr/internal/autosnap"
	"snapmgr/internal/btrfs"
)

//go:embed web/static
var staticFiles embed.FS

func main() {
	if len(os.Args) > 1 && os.Args[1] == "autosnap" {
		// Run from cron: take, replicate and prune scheduled snapshots.
		jobs := os.Getenv("SNAPMGR_JOBS")
		if jobs == "" {
			jobs = autosnap.DefaultJobsFile
		}
		os.Exit(autosnap.Main(os.Args[2:], jobs, autosnap.DefaultLogFile))
	}
	addr := flag.String("addr", ":7890", "address to listen on, e.g. :7890 or 127.0.0.1:7890")
	flag.Parse()

	webRoot, err := fs.Sub(staticFiles, "web/static")
	if err != nil {
		log.Fatalf("embed static files: %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/api/", api.NewMux())
	mux.Handle("/", http.FileServer(http.FS(webRoot)))

	handler := withLogging(mux)

	// Drop any private btrfs top-level mounts on exit, so they never
	// keep Unraid from unmounting a pool when the array stops.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		btrfs.UnmountPrivate()
		os.Exit(0)
	}()

	log.Printf("snapmgr listening on %s", *addr)
	err = http.ListenAndServe(*addr, handler)
	btrfs.UnmountPrivate()
	log.Fatal(err)
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, r.URL.Path)
		next.ServeHTTP(w, r)
	})
}
