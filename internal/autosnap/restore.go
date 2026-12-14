package autosnap

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"snapmgr/internal/buddy"
)

// RestoreName turns autosnap_<stamp>_<period> or manual_<rest> into
// restore_<...>, the name a restored btrfs snapshot gets.
func RestoreName(snap string) string {
	for _, p := range []string{"autosnap_", "manual_"} {
		if rest, ok := strings.CutPrefix(snap, p); ok {
			return "restore_" + rest
		}
	}
	return "restore_" + snap
}

// Restore copies the buddy's copy of snap (of j's source) back here.
//
// btrfs: into the source's .snapshots folder as restore_<...> (read-only,
// like the others). zfs: as it always does: zfs receive into a new
// dataset next to the source, <dataset>_restore_<...>, snapshot name kept.
// Nothing existing is touched. Schedules never prune restore_ copies.
//
// remoteName is the backup's name at the buddy; "" means the one j's
// source has (it differs when the original is gone and the copy goes
// somewhere else).
func Restore(j Job, snap, remoteName string, s buddy.Settings, opt Options) (string, error) {
	if !buddy.SnapNameRe.MatchString(snap) {
		return "", fmt.Errorf("bad snapshot name %q", snap)
	}
	progressLabel = j.Name()
	d, ok := s.Destination(j.Replicate.Dest)
	if !ok {
		return "", fmt.Errorf("destination %q isn't set up in Settings", j.Replicate.Dest)
	}
	c := buddy.Client{Dest: d}
	info, err := c.Info()
	if err != nil {
		return "", err
	}
	store := "folder"
	switch {
	case info.Zfs:
		store = "zfs"
	case info.Btrfs:
		store = "btrfs"
	}
	src := j.Dataset
	if j.Kind == "btrfs" {
		src = filepath.Base(j.Mount) + "/" + j.Path
	}
	name := buddy.RemoteName(src)
	if remoteName != "" {
		if !buddy.ValidRemoteName(remoteName) {
			return "", fmt.Errorf("bad backup name %q", remoteName)
		}
		name = remoteName
	}
	have, err := c.List(store, name)
	if err != nil {
		return "", err
	}
	if indexOf(have.Snaps, snap) < 0 {
		return "", fmt.Errorf("%s has no %s of %s", d.Name, snap, name)
	}
	native := store == j.Kind // same filesystem: a send stream; else rsync

	if j.Kind == "zfs" {
		dest := j.Dataset + "_" + RestoreName(snap)
		if _, err := run("zfs", "list", "-H", "-o", "name", dest); err == nil {
			return "", fmt.Errorf("%s already exists", dest)
		}
		log.Printf("%s: restore %s from %s -> %s (%s)", j.Name(), snap, d.Name, dest, map[bool]string{true: "zfs send", false: "rsync"}[native])
		if opt.DryRun {
			return dest, nil
		}
		if i := strings.LastIndexByte(dest, '/'); i > 0 {
			if _, err := run("zfs", "list", "-H", "-o", "name", dest[:i]); err != nil {
				if _, err := run("zfs", "create", "-p", dest[:i]); err != nil {
					return "", err
				}
			}
		}
		if native {
			return dest, pipe(c.SendCmd(store, name, snap), exec.Command("zfs", "receive", dest))
		}
		if _, err := run("zfs", "create", dest); err != nil {
			return "", err
		}
		mp, err := run("zfs", "get", "-H", "-o", "value", "mountpoint", dest)
		if err != nil {
			return "", err
		}
		if err := c.RsyncFrom(store, name, snap, strings.TrimSpace(mp)); err != nil {
			_, _ = run("zfs", "destroy", "-r", dest)
			return "", err
		}
		return dest, nil
	}

	ss, err := sourceStore(j, opt.DryRun)
	if err != nil {
		return "", err
	}
	dir := ss.(btrfsStore).dir
	dest := filepath.Join(dir, RestoreName(snap))
	if _, err := os.Stat(dest); err == nil {
		return "", fmt.Errorf("%s already exists", dest)
	}
	log.Printf("%s: restore %s from %s -> %s (%s)", j.Name(), snap, d.Name, dest, map[bool]string{true: "btrfs send", false: "rsync"}[native])
	if opt.DryRun {
		return dest, nil
	}
	if native {
		// btrfs receive names it after the sent snapshot: receive into a
		// hidden folder, then rename.
		tmp, err := os.MkdirTemp(dir, ".restore-")
		if err != nil {
			return "", err
		}
		defer os.Remove(tmp)
		if err := pipe(c.SendCmd(store, name, snap), exec.Command("btrfs", "receive", tmp)); err != nil {
			_, _ = run("btrfs", "subvolume", "delete", filepath.Join(tmp, snap))
			return "", err
		}
		if err := os.Rename(filepath.Join(tmp, snap), dest); err != nil {
			return "", err
		}
		return dest, nil
	}
	if _, err := run("btrfs", "subvolume", "create", dest); err != nil {
		return "", err
	}
	if err := c.RsyncFrom(store, name, snap, dest); err != nil {
		_, _ = run("btrfs", "subvolume", "delete", dest)
		return "", err
	}
	if _, err := run("btrfs", "property", "set", "-ts", dest, "ro", "true"); err != nil {
		return dest, err
	}
	return dest, nil
}
