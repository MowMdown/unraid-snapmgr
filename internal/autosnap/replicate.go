package autosnap

import (
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"snapmgr/internal/btrfs"
	"snapmgr/internal/buddy"
)

// target is where replicated snapshots go: a local pool/disk, or a
// buddy's server.
type target interface {
	label() string
	list() (exists bool, snaps []string, err error)
	// receive pipes send (a zfs/btrfs send command) into the target.
	receive(send *exec.Cmd, snap, base string) error
	destroy(snap string) error
}

// ---- local targets ----

type localZfs struct{ dataset string }

func (t localZfs) label() string { return t.dataset }
func (t localZfs) list() (bool, []string, error) {
	names, err := zfsStore{dataset: t.dataset}.list()
	if err != nil {
		if strings.Contains(err.Error(), "does not exist") {
			return false, nil, nil
		}
		return false, nil, err
	}
	return true, names, nil
}
func (t localZfs) receive(send *exec.Cmd, snap, base string) error {
	args := []string{"receive", "-u"}
	if base != "" {
		args = append(args, "-F")
	}
	return pipe(send, exec.Command("zfs", append(args, t.dataset)...))
}
func (t localZfs) destroy(snap string) error { return zfsStore{dataset: t.dataset}.destroy(snap) }

type localBtrfs struct{ dir string }

func (t localBtrfs) label() string { return t.dir }
func (t localBtrfs) list() (bool, []string, error) {
	names, err := btrfsStore{dir: t.dir}.list()
	return names != nil, names, err
}
func (t localBtrfs) receive(send *exec.Cmd, snap, base string) error {
	if _, err := run("mkdir", "-p", t.dir); err != nil {
		return err
	}
	if err := pipe(send, exec.Command("btrfs", "receive", t.dir)); err != nil {
		_, _ = run("btrfs", "subvolume", "delete", filepath.Join(t.dir, snap)) // no half snapshots
		return err
	}
	return nil
}
func (t localBtrfs) destroy(snap string) error { return btrfsStore{dir: t.dir}.destroy(snap) }

// ---- buddy target ----

type buddyTarget struct {
	c     buddy.Client
	mode  buddy.Mode
	store string
	name  string // RemoteName of the source
}

func (t buddyTarget) label() string { return t.c.Dest.Name + ":" + t.name }
func (t buddyTarget) list() (bool, []string, error) {
	r, err := t.c.List(t.mode.Store, t.name)
	return r.Exists, r.Snaps, err
}
func (t buddyTarget) receive(send *exec.Cmd, snap, base string) error {
	return pipe(send, t.c.RecvCmd(t.mode.Store, t.name, snap, base))
}
func (t buddyTarget) destroy(snap string) error { return t.c.Destroy(t.mode.Store, t.name, snap) }

// buddyFor connects to job j's destination and agrees on how to send.
func buddyFor(j Job, s buddy.Settings) (buddy.Client, buddy.Mode, error) {
	d, ok := s.Destination(j.Replicate.Dest)
	if !ok {
		return buddy.Client{}, buddy.Mode{}, fmt.Errorf("destination %q isn't set up in Settings", j.Replicate.Dest)
	}
	c := buddy.Client{Dest: d}
	info, err := c.Info()
	if err != nil {
		return c, buddy.Mode{}, err
	}
	mode, err := buddy.ChooseMode(j.Kind, info)
	return c, mode, err
}

// localTarget is a local replication target (same kind as the source).
func localTarget(j Job, suffix string) target {
	if j.Kind == "zfs" {
		return localZfs{dataset: j.Replicate.Target + suffix}
	}
	return localBtrfs{dir: j.Replicate.Target}
}

// replicate sends job j's autosnaps to its target, syncoid style: find the
// newest snapshot both sides have, then send everything newer
// incrementally. The first run sends only the newest snapshot in full.
// Buddies that don't offer the source's filesystem get an rsync copy
// instead. It returns the newest snapshot both sides now have (the base
// the source must keep for the next incremental send; "" for rsync).
func replicate(j Job, s buddy.Settings, opt Options) (string, error) {
	var c buddy.Client
	var mode buddy.Mode
	remote := j.Replicate.Dest != ""
	if remote {
		var err error
		if c, mode, err = buddyFor(j, s); err != nil {
			return "", err
		}
		log.Printf("%s: -> %s using %s", j.Name(), c.Dest.Name, mode)
	}
	targetFor := func(src, suffix string) target {
		if !remote {
			return localTarget(j, suffix)
		}
		return buddyTarget{c: c, mode: mode, name: buddy.RemoteName(src)}
	}

	if j.Kind == "zfs" {
		datasets := []string{j.Dataset}
		if j.Recursive {
			out, err := run("zfs", "list", "-H", "-o", "name", "-r", "-t", "filesystem,volume", j.Dataset)
			if err != nil {
				return "", err
			}
			datasets = strings.Fields(out)
		}
		var base string
		for _, ds := range datasets {
			t := targetFor(ds, strings.TrimPrefix(ds, j.Dataset))
			names, err := zfsStore{dataset: ds}.list()
			if err != nil {
				return base, err
			}
			allSnaps, err := zfsSnapsByTxg(ds)
			if err != nil {
				return base, err
			}
			enc, _ := run("zfs", "get", "-H", "-o", "value", "encryption", ds)
			encrypted := strings.TrimSpace(enc) != "off" && strings.TrimSpace(enc) != ""
			var b string
			if mode.Rsync {
				if encrypted {
					return base, fmt.Errorf("%s is encrypted, but %s only offers rsync storage, which would hold it unencrypted; not sending", ds, c.Dest.Name)
				}
				mp, err := run("zfs", "get", "-H", "-o", "value", "mountpoint", ds)
				if err != nil {
					return base, err
				}
				mp = strings.TrimSpace(mp)
				err = rsyncAll(j, parseSnaps(names), t.(buddyTarget), opt, func(snap string) string {
					return filepath.Join(mp, ".zfs", "snapshot", snap)
				}, zfsChildren(ds))
				if err != nil {
					return base, fmt.Errorf("%s: %w", ds, err)
				}
				continue
			}
			b, err = sendAll(j, parseSnaps(names), t, opt, func(snap, parent string) *exec.Cmd {
				args := []string{"send"}
				if encrypted {
					args = append(args, "-w") // raw: stays encrypted, the target never gets the key
				}
				if parent != "" {
					args = append(args, "-I", ds+"@"+parent)
				}
				return exec.Command("zfs", append(args, ds+"@"+snap)...)
			}, true, allSnaps)
			if ds == j.Dataset {
				base = b
			}
			if err != nil {
				return base, fmt.Errorf("%s: %w", ds, err)
			}
		}
		return base, nil
	}

	src, err := sourceStore(j, opt.DryRun)
	if err != nil {
		return "", err
	}
	dir := src.(btrfsStore).dir
	names, err := src.list()
	if err != nil {
		return "", err
	}
	t := targetFor(filepath.Base(j.Mount)+"/"+j.Path, "")
	if mode.Rsync {
		return "", rsyncAll(j, parseSnaps(names), t.(buddyTarget), opt, func(snap string) string {
			return filepath.Join(dir, snap)
		}, btrfsChildren(j))
	}
	return sendAll(j, parseSnaps(names), t, opt, func(snap, parent string) *exec.Cmd {
		if parent == "" {
			return exec.Command("btrfs", "send", filepath.Join(dir, snap))
		}
		return exec.Command("btrfs", "send", "-p", filepath.Join(dir, parent), filepath.Join(dir, snap))
	}, false, nil)
}

// rsyncAll copies the newest source snapshot to the buddy (if it doesn't
// have it yet) and names it there like the source (all names taken at
// that moment, e.g. _daily and _weekly). The buddy keeps history itself.
func rsyncAll(j Job, src []Snap, t buddyTarget, opt Options, path func(snap string) string, exclude []string) error {
	if len(src) == 0 {
		return nil
	}
	_, dstNames, err := t.list()
	if err != nil {
		return err
	}
	dst := parseSnaps(dstNames)
	have := map[string]bool{}
	for _, d := range dst {
		have[d.Name] = true
	}
	newest := src[len(src)-1]
	// Every point in time newer than the target's newest copy, oldest
	// first; snapshots taken together (frequent, hourly, ...) share one copy.
	prev := ""
	var after time.Time
	if len(dst) > 0 {
		prev = dst[len(dst)-1].Name
		after = dst[len(dst)-1].Time
	}
	for i := 0; i < len(src); {
		k := i
		var names []string
		for ; k < len(src) && src[k].Time.Equal(src[i].Time); k++ {
			if !have[src[k].Name] {
				names = append(names, src[k].Name)
			}
		}
		if len(names) > 0 && (prev == "" || src[i].Time.After(after)) {
			log.Printf("%s: rsync %s -> %s (%s)", j.Name(), strings.Join(names, ", "), t.label(), t.mode)
			if !opt.DryRun {
				if err := t.c.Rsync(t.mode.Store, t.name, names[0], prev, path(names[0]), exclude); err != nil {
					return err
				}
				if err := t.c.Commit(t.mode.Store, t.name, names...); err != nil {
					return err
				}
			}
			prev, after = names[0], src[i].Time
		}
		i = k
	}
	pruneTarget(j, t, newest.Name, opt)
	return nil
}

// pruneTarget applies the job's keep counts on the target if asked,
// keeping protect.
func pruneTarget(j Job, t target, protect string, opt Options) {
	if !j.Replicate.Prune || opt.DryRun {
		return
	}
	_, names, err := t.list()
	if err != nil {
		return
	}
	for _, s := range expired(j.Keep, parseSnaps(names), map[string]bool{protect: true}) {
		log.Printf("%s: prune %s on %s", j.Name(), s.Name, t.label())
		if err := t.destroy(s.Name); err != nil {
			log.Printf("%s: prune %s on %s: %v", j.Name(), s.Name, t.label(), err)
		}
	}
}

// sendAll brings target up to date with src (oldest first) and prunes it
// if asked. zfs sends everything since the base in one -I stream
// (oneStream); btrfs sends each snapshot on its own.
//
// allSrc (zfs only) is every source snapshot oldest first, any name: a
// manual_ one sent by hand may be the newest both sides have, and the
// next stream must start there, or zfs would roll it back.
func sendAll(j Job, src []Snap, t target, opt Options, send func(snap, parent string) *exec.Cmd, oneStream bool, allSrc []string) (string, error) {
	if len(src) == 0 {
		return "", nil
	}
	exists, dstNames, err := t.list()
	if err != nil {
		return "", err
	}
	dst := parseSnaps(dstNames)
	common := newestCommon(src, dst)
	if allSrc != nil {
		if any := zfsNewestCommon(allSrc, dstNames); any != "" {
			common = any
		}
	}
	if common == "" && (len(dst) > 0 || (exists && oneStream)) {
		return "", fmt.Errorf("%s already has data but no snapshot in common with the source; not overwriting it", t.label())
	}

	// Everything the schedule keeps goes over, not just the newest.
	have := map[string]bool{}
	for _, d := range dst {
		have[d.Name] = true
	}
	newest := src[len(src)-1]
	type step struct {
		snap   Snap
		parent string
	}
	var todo []step
	switch {
	case oneStream && common == "":
		// zfs, first time: the oldest in full, then -I to the newest
		// brings everything between.
		todo = append(todo, step{src[0], ""})
		if len(src) > 1 {
			todo = append(todo, step{newest, src[0].Name})
		}
	case oneStream:
		// zfs can only add snapshots after the newest common one.
		if allSrc == nil || indexOf(allSrc, newest.Name) > indexOf(allSrc, common) {
			if newest.Name != common {
				todo = append(todo, step{newest, common})
			}
		}
	default:
		// btrfs: every missing one in time order, each from the one
		// before it (or, before the first common one, from that).
		parent := ""
		for _, sn := range src {
			if have[sn.Name] {
				parent = sn.Name
				break
			}
		}
		for _, sn := range src {
			if have[sn.Name] {
				parent = sn.Name
				continue
			}
			todo = append(todo, step{sn, parent})
			parent = sn.Name
		}
	}

	for _, st := range todo {
		how := "full"
		if st.parent != "" {
			how = "from " + st.parent
		}
		log.Printf("%s: send %s (%s) -> %s", j.Name(), st.snap.Name, how, t.label())
		if !opt.DryRun {
			if err := t.receive(send(st.snap.Name, st.parent), st.snap.Name, st.parent); err != nil {
				return common, err
			}
		}
	}
	// Both sides now have the newest: the base for next time.
	pruneTarget(j, t, newest.Name, opt)
	return newest.Name, nil
}

// newestCommon is the newest of src also in dst ("" if none).
func newestCommon(src, dst []Snap) string {
	have := map[string]bool{}
	for _, s := range dst {
		have[s.Name] = true
	}
	for i := len(src) - 1; i >= 0; i-- {
		if have[src[i].Name] {
			return src[i].Name
		}
	}
	return ""
}

// zfsChildren returns ds's child datasets as paths relative to it. In a
// snapshot they show as empty folders; rsync copies leave them out.
func zfsChildren(ds string) []string {
	out, err := run("zfs", "list", "-H", "-o", "name", "-r", "-t", "filesystem", ds)
	if err != nil {
		return nil
	}
	var rel []string
	for _, n := range strings.Fields(out) {
		if strings.HasPrefix(n, ds+"/") {
			rel = append(rel, strings.TrimPrefix(n, ds+"/"))
		}
	}
	return rel
}

// btrfsChildren returns the subvolumes inside job j's subvolume, relative
// to it (empty folders in its snapshots).
func btrfsChildren(j Job) []string {
	subs, err := btrfs.ListSubvolumes(j.Mount)
	if err != nil {
		return nil
	}
	var rel []string
	for _, sv := range subs {
		if strings.HasPrefix(sv.Path, j.Path+"/") {
			rel = append(rel, strings.TrimPrefix(sv.Path, j.Path+"/"))
		}
	}
	return rel
}
