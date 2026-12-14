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
	"snapmgr/internal/buddy"
)

//go:embed web/static
var staticFiles embed.FS

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "autosnap":
			// Run from cron: take, replicate and prune scheduled snapshots.
			os.Exit(autosnap.Main(os.Args[2:], api.JobsFile(), api.SettingsFile(), autosnap.DefaultLogFile))
		case "receive":
			// Run by sshd for a buddy's key: `receive --buddy NAME`.
			if len(os.Args) != 4 || os.Args[2] != "--buddy" {
				log.Fatal("usage: snapmgr receive --buddy NAME")
			}
			os.Exit(buddy.Serve(api.SettingsFile(), os.Args[3], os.Stdin, os.Stdout, os.Stderr))
		}
	}
	addr := flag.String("addr", "127.0.0.1:7890", "address to listen on: 127.0.0.1:7890 (only via Unraid's page) or :7890 (the LAN too)")
	flag.Parse()

	webRoot, err := fs.Sub(staticFiles, "web/static")
	if err != nil {
		log.Fatalf("embed static files: %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/api/", api.NewMux())
	mux.Handle("/", http.FileServer(http.FS(webRoot)))

	handler := withLogging(guard(mux))

	// Drop any private btrfs top-level mounts on exit, so they never
	// keep Unraid from unmounting a pool when the array stops.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		btrfs.UnmountPrivate()
		os.Exit(0)
	}()

	// Keep buddy keys in authorized_keys in step with settings.
	if s, err := buddy.Load(api.SettingsFile()); err == nil {
		if err := buddy.SyncAuthorizedKeys(s); err != nil {
			log.Printf("authorized_keys: %v", err)
		}
	}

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
