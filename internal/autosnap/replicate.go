package autosnap

import (
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"strings"
)

// replicate sends job j's autosnaps to its target, syncoid style: find the
// newest snapshot both sides have, then send everything newer
// incrementally. The first run sends only the newest snapshot in full.
// It returns the newest snapshot both sides now have (the next base).
func replicate(j Job, opt Options) (string, error) {
	dst := runner{host: j.Replicate.Host, port: j.Replicate.Port}
	switch j.Kind {
	case "zfs":
		datasets := []string{j.Dataset}
		if j.Recursive {
			out, err := runner{}.run("zfs", "list", "-H", "-o", "name", "-r", "-t", "filesystem,volume", j.Dataset)
			if err != nil {
				return "", err
			}
			datasets = strings.Fields(out)
		}
		var base string
		for _, ds := range datasets {
			target := j.Replicate.Target + strings.TrimPrefix(ds, j.Dataset)
			b, err := replicateZfs(j, ds, target, dst, opt)
			if ds == j.Dataset {
				base = b
			}
			if err != nil {
				return base, fmt.Errorf("%s: %w", ds, err)
			}
		}
		return base, nil
	case "btrfs":
		return replicateBtrfs(j, dst, opt)
	}
	return "", fmt.Errorf("unknown kind %q", j.Kind)
}

func where(r runner, target string) string {
	if r.local() {
		return target
	}
	return r.host + ":" + target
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

func replicateZfs(j Job, srcDs, dstDs string, dst runner, opt Options) (string, error) {
	srcNames, err := zfsStore{dataset: srcDs}.list()
	if err != nil {
		return "", err
	}
	src := parseSnaps(srcNames)
	if len(src) == 0 {
		return "", nil
	}
	newest := src[len(src)-1].Name

	target := zfsStore{r: dst, dataset: dstDs}
	dstNames, err := target.list()
	exists := true
	if err != nil {
		if !strings.Contains(err.Error(), "does not exist") {
			return "", err
		}
		exists = false
	}
	dstSnaps := parseSnaps(dstNames)
	common := newestCommon(src, dstSnaps)
	if exists && common == "" {
		return "", fmt.Errorf("%s exists but shares no snapshot with %s; not overwriting it (pick a new target or remove it)", where(dst, dstDs), srcDs)
	}

	if common != newest {
		var send, recv []string
		if common == "" {
			log.Printf("%s: replicate %s@%s -> %s (full)", j.Name(), srcDs, newest, where(dst, dstDs))
			send = []string{"send", srcDs + "@" + newest}
			recv = []string{"receive", "-u", dstDs}
		} else {
			log.Printf("%s: replicate %s@%s..%s -> %s", j.Name(), srcDs, common, newest, where(dst, dstDs))
			send = []string{"send", "-I", srcDs + "@" + common, srcDs + "@" + newest}
			recv = []string{"receive", "-u", "-F", dstDs}
		}
		if !opt.DryRun {
			if err := pipe(exec.Command("zfs", send...), dst.cmd("zfs", recv...)); err != nil {
				return common, err
			}
		}
		common = newest
	}

	if j.Replicate.Prune && exists && !opt.DryRun {
		if dstNames, err = target.list(); err == nil {
			pruneTarget(j, target, parseSnaps(dstNames), common, where(dst, dstDs))
		}
	}
	return common, nil
}

func replicateBtrfs(j Job, dst runner, opt Options) (string, error) {
	srcStore, err := sourceStore(j, opt.DryRun)
	if err != nil {
		return "", err
	}
	srcDir := srcStore.(btrfsStore).dir
	srcNames, err := srcStore.list()
	if err != nil {
		return "", err
	}
	src := parseSnaps(srcNames)
	if len(src) == 0 {
		return "", nil
	}

	target := btrfsStore{r: dst, dir: j.Replicate.Target}
	if !opt.DryRun {
		if _, err := dst.run("mkdir", "-p", target.dir); err != nil {
			return "", err
		}
	}
	dstNames, _ := target.list()
	dstSnaps := parseSnaps(dstNames)
	common := newestCommon(src, dstSnaps)
	if common == "" && len(dstSnaps) > 0 {
		return "", fmt.Errorf("%s has autosnaps but none in common with the source; not sending (pick a new target folder)", where(dst, target.dir))
	}

	// What to send: everything after common, or just the newest at first.
	var todo []Snap
	if common == "" {
		todo = src[len(src)-1:]
	} else {
		for i, s := range src {
			if s.Name == common {
				todo = src[i+1:]
			}
		}
	}

	parent := common
	for _, s := range todo {
		args := []string{"send"}
		if parent != "" {
			args = append(args, "-p", filepath.Join(srcDir, parent))
			log.Printf("%s: replicate %s (from %s) -> %s", j.Name(), s.Name, parent, where(dst, target.dir))
		} else {
			log.Printf("%s: replicate %s (full) -> %s", j.Name(), s.Name, where(dst, target.dir))
		}
		args = append(args, filepath.Join(srcDir, s.Name))
		if !opt.DryRun {
			if err := pipe(exec.Command("btrfs", args...), dst.cmd("btrfs", "receive", target.dir)); err != nil {
				// Don't leave a half-received subvolume behind.
				_, _ = dst.run("btrfs", "subvolume", "delete", filepath.Join(target.dir, s.Name))
				return parent, err
			}
		}
		parent = s.Name
	}

	if j.Replicate.Prune && !opt.DryRun {
		if dstNames, err = target.list(); err == nil {
			pruneTarget(j, target, parseSnaps(dstNames), parent, where(dst, target.dir))
		}
	}
	return parent, nil
}

// pruneTarget applies the job's keep counts on a replication target,
// keeping base (the next incremental's parent).
func pruneTarget(j Job, target store, snaps []Snap, base, label string) {
	for _, s := range expired(j.Keep, snaps, map[string]bool{base: true}) {
		log.Printf("%s: prune %s on %s", j.Name(), s.Name, label)
		if err := target.destroy(s.Name); err != nil {
			log.Printf("%s: prune %s on %s: %v", j.Name(), s.Name, label, err)
		}
	}
}
