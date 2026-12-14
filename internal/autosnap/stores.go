package autosnap

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"snapmgr/internal/btrfs"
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
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	send.Stdout, recv.Stdin = w, r
	if err := recv.Start(); err != nil {
		r.Close()
		w.Close()
		return err
	}
	if err := send.Start(); err != nil {
		r.Close()
		w.Close()
		_ = recv.Wait()
		return err
	}
	// The children hold their own copies now.
	r.Close()
	w.Close()
	se := send.Wait()
	re := recv.Wait()
	if se != nil || re != nil {
		return fmt.Errorf("send: %v %s / receive: %v %s", se, strings.TrimSpace(sendErr.String()), re, strings.TrimSpace(recvErr.String()))
	}
	return nil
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
