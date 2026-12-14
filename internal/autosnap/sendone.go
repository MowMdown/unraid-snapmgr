package autosnap

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"snapmgr/internal/buddy"
)

// SendOne sends a single snapshot (autosnap_ or manual_) of j's source to
// j's replication target (a buddy, or a local dataset/folder), next to
// what the schedule sends there. Schedules never prune manual_ ones.
func SendOne(j Job, snap string, s buddy.Settings, opt Options) error {
	if !buddy.SnapNameRe.MatchString(snap) {
		return fmt.Errorf("only autosnap_ and manual_ snapshots can be sent (%q)", snap)
	}
	progressLabel = j.Name()
	var c buddy.Client
	var mode buddy.Mode
	remote := j.Replicate.Dest != ""
	if remote {
		var err error
		if c, mode, err = buddyFor(j, s); err != nil {
			return err
		}
	} else if j.Replicate.Target == "" {
		return fmt.Errorf("no target given")
	}
	if j.Kind == "zfs" {
		return sendOneZfs(j, snap, c, mode, remote, opt)
	}
	return sendOneBtrfs(j, snap, c, mode, remote, opt)
}

func sendOneZfs(j Job, snap string, c buddy.Client, mode buddy.Mode, remote bool, opt Options) error {
	ds := j.Dataset
	src, err := zfsSnapsByTxg(ds)
	if err != nil {
		return err
	}
	idx := indexOf(src, snap)
	if idx < 0 {
		return fmt.Errorf("%s@%s doesn't exist", ds, snap)
	}
	var t target = localZfs{dataset: j.Replicate.Target}
	if remote {
		t = buddyTarget{c: c, mode: mode, name: buddy.RemoteName(ds)}
	}
	exists, dst, err := t.list()
	if err != nil {
		return err
	}
	if indexOf(dst, snap) >= 0 {
		log.Printf("%s: %s is already on %s", j.Name(), snap, t.label())
		return nil
	}
	enc, _ := run("zfs", "get", "-H", "-o", "value", "encryption", ds)
	encrypted := strings.TrimSpace(enc) != "off" && strings.TrimSpace(enc) != ""
	if remote && mode.Rsync {
		if encrypted {
			return fmt.Errorf("%s is encrypted, but %s only offers rsync storage; not sending", ds, c.Dest.Name)
		}
		mp, err := run("zfs", "get", "-H", "-o", "value", "mountpoint", ds)
		if err != nil {
			return err
		}
		return rsyncOne(j, t.(buddyTarget), snap, filepath.Join(strings.TrimSpace(mp), ".zfs", "snapshot", snap), dst, zfsChildren(ds), opt)
	}
	// zfs can only add a snapshot after the target's newest, from a
	// snapshot both sides have.
	from := zfsNewestCommon(src, dst)
	switch {
	case from == "" && exists:
		return fmt.Errorf("%s already has data but no snapshot in common with %s; not overwriting it", t.label(), ds)
	case from != "" && idx < indexOf(src, from):
		return fmt.Errorf("zfs can only add snapshots newer than %s, the newest one %s already has", from, t.label())
	}
	args := []string{"send"}
	if encrypted {
		args = append(args, "-w")
	}
	if from != "" {
		args = append(args, "-i", ds+"@"+from)
	}
	how := "full"
	if from != "" {
		how = "from " + from
	}
	log.Printf("%s: send %s (%s) -> %s, manual", j.Name(), snap, how, t.label())
	if opt.DryRun {
		return nil
	}
	return t.receive(exec.Command("zfs", append(args, ds+"@"+snap)...), snap, from)
}

func sendOneBtrfs(j Job, snap string, c buddy.Client, mode buddy.Mode, remote bool, opt Options) error {
	ss, err := sourceStore(j, true)
	if err != nil {
		return err
	}
	dir := ss.(btrfsStore).dir
	if _, err := os.Stat(filepath.Join(dir, snap)); err != nil {
		return fmt.Errorf("%s doesn't exist", filepath.Join(dir, snap))
	}
	src, err := ss.list()
	if err != nil {
		return err
	}
	var t target = localBtrfs{dir: j.Replicate.Target}
	if remote {
		t = buddyTarget{c: c, mode: mode, name: buddy.RemoteName(filepath.Base(j.Mount) + "/" + j.Path)}
	}
	_, dst, err := t.list()
	if err != nil {
		return err
	}
	if indexOf(dst, snap) >= 0 {
		log.Printf("%s: %s is already on %s", j.Name(), snap, t.label())
		return nil
	}
	if remote && mode.Rsync {
		return rsyncOne(j, t.(buddyTarget), snap, filepath.Join(dir, snap), dst, btrfsChildren(j), opt)
	}
	// Any snapshot both sides have works as parent; the closest in time
	// gives the smallest send.
	parent := closest(snap, intersect(src, dst))
	how := "full"
	cmd := exec.Command("btrfs", "send", filepath.Join(dir, snap))
	if parent != "" {
		how = "from " + parent
		cmd = exec.Command("btrfs", "send", "-p", filepath.Join(dir, parent), filepath.Join(dir, snap))
	}
	log.Printf("%s: send %s (%s) -> %s, manual", j.Name(), snap, how, t.label())
	if opt.DryRun {
		return nil
	}
	return t.receive(cmd, snap, parent)
}

// rsyncOne copies one snapshot folder to a buddy that stores rsync copies.
func rsyncOne(j Job, t buddyTarget, snap, path string, dst, exclude []string, opt Options) error {
	prev := closest(snap, dst) // hardlink base: the nearest copy there
	log.Printf("%s: rsync %s -> %s (%s), manual", j.Name(), snap, t.label(), t.mode)
	if opt.DryRun {
		return nil
	}
	if err := t.c.Rsync(t.mode.Store, t.name, snap, prev, path, exclude); err != nil {
		return err
	}
	return t.c.Commit(t.mode.Store, t.name, snap)
}

// zfsSnapsByTxg lists ds's snapshots oldest first.
func zfsSnapsByTxg(ds string) ([]string, error) {
	out, err := run("zfs", "list", "-H", "-o", "name", "-s", "createtxg", "-t", "snapshot", "-d", "1", ds)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Fields(out) {
		if i := strings.IndexByte(l, '@'); i >= 0 {
			names = append(names, l[i+1:])
		}
	}
	return names, nil
}

// zfsNewestCommon is the newest snapshot of src (oldest first) that dst
// has, whatever its name.
func zfsNewestCommon(src, dst []string) string {
	for i := len(src) - 1; i >= 0; i-- {
		if indexOf(dst, src[i]) >= 0 {
			return src[i]
		}
	}
	return ""
}

// snapTime reads the time in an autosnap_ or manual_ name.
func snapTime(name string) (time.Time, bool) {
	if s, ok := parseSnap(name); ok {
		return s.Time, true
	}
	rest, ok := strings.CutPrefix(name, "manual_")
	if !ok || len(rest) < 19 {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("2006-01-02_15-04-05", strings.ReplaceAll(rest[:19], ":", "-"), time.Local)
	return t, err == nil
}

// closest picks the name in names nearest in time to snap ("" if none).
func closest(snap string, names []string) string {
	st, ok := snapTime(snap)
	best, bestD := "", time.Duration(-1)
	for _, n := range names {
		if !buddy.SnapNameRe.MatchString(n) {
			continue
		}
		nt, ok2 := snapTime(n)
		d := time.Duration(0)
		if ok && ok2 {
			d = st.Sub(nt)
			if d < 0 {
				d = -d
			}
		}
		if bestD < 0 || d < bestD {
			best, bestD = n, d
		}
	}
	return best
}

func intersect(a, b []string) []string {
	var out []string
	for _, x := range a {
		if indexOf(b, x) >= 0 {
			out = append(out, x)
		}
	}
	return out
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}
