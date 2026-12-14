package autosnap

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"snapmgr/internal/btrfs"
	"snapmgr/internal/buddy"
)

func run(name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	var out, stderr bytes.Buffer
	c.Stdout, c.Stderr = &out, &stderr
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

// pipe runs send | recv through an OS pipe (so if recv dies, send gets
// EPIPE instead of hanging) and reports both sides' errors.
func pipe(send, recv *exec.Cmd) error {
	var sendErr, recvErr bytes.Buffer
	send.Stderr, recv.Stderr = &sendErr, &recvErr
	// send -> (us, counting) -> recv. A dead receiver makes our copy fail
	// and close the send side, so neither end hangs.
	sr, sw, err := os.Pipe()
	if err != nil {
		return err
	}
	rr, rw, err := os.Pipe()
	if err != nil {
		sr.Close()
		sw.Close()
		return err
	}
	send.Stdout, recv.Stdin = sw, rr
	if err := recv.Start(); err != nil {
		sr.Close()
		sw.Close()
		rr.Close()
		rw.Close()
		return err
	}
	if err := send.Start(); err != nil {
		sr.Close()
		sw.Close()
		rr.Close()
		rw.Close()
		_ = recv.Wait()
		return err
	}
	sw.Close() // the children hold their own copies now
	rr.Close()

	var n atomic.Int64
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(countWriter{rw, &n}, sr)
		rw.Close()
		sr.Close()
		close(done)
	}()
	start := time.Now()
	tick := time.NewTicker(progressEvery)
wait:
	for {
		select {
		case <-done:
			break wait
		case <-tick.C:
			el := time.Since(start)
			log.Printf("%s: progress %s · %s/s", progressLabel, humanBytes(n.Load()), humanBytes(int64(float64(n.Load())/el.Seconds())))
		}
	}
	tick.Stop()
	se := send.Wait()
	re := recv.Wait()
	if se != nil || re != nil {
		return fmt.Errorf("send: %v %s / receive: %v %s", se, strings.TrimSpace(sendErr.String()), re, strings.TrimSpace(recvErr.String()))
	}
	logMoved(n.Load(), time.Since(start))
	return nil
}

// progressLabel is the job name progress lines are logged under (runs
// are one job at a time).
var progressLabel string

const progressEvery = 30 * time.Second

// logMoved logs how much a send moved, if it was worth mentioning.
func logMoved(bytes int64, el time.Duration) {
	if bytes < 1<<20 && el < 10*time.Second {
		return
	}
	rate := ""
	if el >= time.Second {
		rate = " · " + humanBytes(int64(float64(bytes)/el.Seconds())) + "/s"
	}
	log.Printf("%s: moved %s in %s%s", progressLabel, humanBytes(bytes), el.Round(time.Second), rate)
}

type countWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countWriter) Write(p []byte) (int, error) {
	k, err := c.w.Write(p)
	c.n.Add(int64(k))
	return k, err
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// ---- zfs ----

// zfsStore is the snapshots of one dataset (and its children with -r).
type zfsStore struct {
	dataset   string
	recursive bool
}

func (z zfsStore) stampFormat() string { return "2006-01-02_15:04:05" } // sanoid's format

func (z zfsStore) list() ([]string, error) {
	out, err := run("zfs", "list", "-H", "-o", "name", "-t", "snapshot", "-d", "1", z.dataset)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if i := strings.IndexByte(l, '@'); i >= 0 {
			names = append(names, l[i+1:])
		}
	}
	return names, nil
}

func (z zfsStore) take(name string) error {
	args := []string{"snapshot"}
	if z.recursive {
		args = append(args, "-r")
	}
	_, err := run("zfs", append(args, z.dataset+"@"+name)...)
	return err
}

func (z zfsStore) destroy(name string) error {
	args := []string{"destroy"}
	if z.recursive {
		args = append(args, "-r")
	}
	_, err := run("zfs", append(args, z.dataset+"@"+name)...)
	return err
}

// ---- btrfs ----

// btrfsStore is a folder of read-only snapshot subvolumes: top/.snapshots/<path>
// on the source, or a local replication target folder.
type btrfsStore struct {
	dir    string
	source string // subvolume to snapshot (source store only)
}

func (b btrfsStore) stampFormat() string { return "2006-01-02_15-04-05" } // no ':' (SMB-safe)

func (b btrfsStore) list() ([]string, error) {
	out, err := run("ls", "-1A", b.dir)
	if err != nil {
		if strings.Contains(err.Error(), "No such file") {
			return nil, nil // nothing taken yet
		}
		return nil, err
	}
	return strings.Fields(out), nil
}

func (b btrfsStore) take(name string) error {
	_, err := run("btrfs", "subvolume", "snapshot", "-r", b.source, filepath.Join(b.dir, name))
	return err
}

func (b btrfsStore) destroy(name string) error {
	_, err := run("btrfs", "subvolume", "delete", filepath.Join(b.dir, name))
	return err
}

// sourceStore is where job j keeps its snapshots on this machine. A dry
// run doesn't create the btrfs .snapshots folders.
func sourceStore(j Job, dryRun bool) (store, error) {
	switch j.Kind {
	case "zfs":
		if j.Dataset == "" {
			return nil, fmt.Errorf("no dataset set")
		}
		return zfsStore{dataset: j.Dataset, recursive: j.Recursive}, nil
	case "btrfs":
		top, err := btrfs.TopPath(j.Mount)
		if err != nil {
			return nil, err
		}
		rel := strings.Trim(j.Path, "/")
		dir := filepath.Join(top, btrfs.SnapshotDir, rel)
		if !dryRun {
			if dir, err = btrfs.EnsureSnapshotDir(top, rel); err != nil {
				return nil, err
			}
		}
		return btrfsStore{dir: dir, source: filepath.Join(top, j.Path)}, nil
	}
	return nil, fmt.Errorf("unknown kind %q", j.Kind)
}

func init() {
	buddy.RsyncProgress = func(final bool, bytes int64, percent, rate string) {
		if final {
			log.Printf("%s: moved %s · %s", progressLabel, humanBytes(bytes), rate)
			return
		}
		log.Printf("%s: progress %s · %s · %s", progressLabel, humanBytes(bytes), percent, rate)
	}
}
