// Package btrfs wraps the `btrfs` command line tool to discover and manage
// btrfs filesystems, subvolumes, and snapshots.
//
// Every operation runs against the filesystem's top-level subvolume (id 5).
// If the host hasn't mounted it (Unraid mounts a subvolume, not id 5),
// snapmgr mounts it privately under diskutil.PrivateRoot -- see TopPath.
package btrfs

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"snapmgr/internal/diskutil"
)

// Filesystem describes one mounted btrfs filesystem.
type Filesystem struct {
	Device     string `json:"device"`
	Mountpoint string `json:"mountpoint"`
	Label      string `json:"label"`
	UUID       string `json:"uuid"`
	TotalBytes uint64 `json:"totalBytes"`
	UsedBytes  uint64 `json:"usedBytes"`
	FreeBytes  uint64 `json:"freeBytes"`
}

// Subvolume describes one subvolume (which may or may not be a snapshot).
type Subvolume struct {
	ID         int    `json:"id"`
	ParentID   int    `json:"parentId"`
	TopLevel   int    `json:"topLevel"`
	ParentUUID string `json:"parentUuid"`
	UUID       string `json:"uuid"`
	Path       string `json:"path"`    // relative to the top-level subvolume (id 5)
	AbsPath    string `json:"absPath"` // path snapmgr operates on (may be a private mount)
	// VisiblePath is where the subvolume shows up on the host's own mounts
	// (e.g. /mnt/cache/appdata); empty if it isn't under any of them.
	VisiblePath string `json:"visiblePath"`
	IsSnapshot  bool   `json:"isSnapshot"`
	// Received is set on subvolumes made by `btrfs receive` (backups
	// from elsewhere, e.g. a buddy's snapshots).
	Received bool `json:"received"`
}

// runBtrfs executes the btrfs CLI and returns stdout, or a descriptive error
// including stderr on failure.
func runBtrfs(args ...string) (string, error) {
	cmd := exec.Command("btrfs", args...)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("btrfs %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

// ListFilesystems returns every mounted btrfs filesystem, one entry per
// physical filesystem (deduplicated across multiple subvolume mounts).
func ListFilesystems() ([]Filesystem, error) {
	roots, err := diskutil.ListBtrfsRoots()
	if err != nil {
		return nil, err
	}

	label, uuid := map[string]string{}, map[string]string{}
	parseFilesystemShow(label, uuid)

	fss := make([]Filesystem, 0, len(roots))
	for _, r := range roots {
		fs := Filesystem{
			Device:     r.Device,
			Mountpoint: r.Mountpoint,
			Label:      label[r.Device],
			UUID:       uuid[r.Device],
		}
		if total, used, free, err := statfs(r.Mountpoint); err == nil {
			fs.TotalBytes, fs.UsedBytes, fs.FreeBytes = total, used, free
		}
		fss = append(fss, fs)
	}
	return fss, nil
}

// parseFilesystemShow best-effort populates device->label and device->uuid
// maps from `btrfs filesystem show`. Any failure is silently ignored since
// label/uuid are cosmetic.
func parseFilesystemShow(label, uuid map[string]string) {
	out, err := runBtrfs("filesystem", "show")
	if err != nil {
		return
	}
	var curLabel, curUUID string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "Label:"):
			rest := strings.TrimPrefix(line, "Label:")
			parts := strings.SplitN(rest, "uuid:", 2)
			curLabel = strings.Trim(strings.TrimSpace(parts[0]), "'\"")
			if curLabel == "none" {
				curLabel = ""
			}
			if len(parts) == 2 {
				curUUID = strings.TrimSpace(parts[1])
			}
		case strings.HasPrefix(line, "devid"):
			fields := strings.Fields(line)
			for i, f := range fields {
				if f == "path" && i+1 < len(fields) {
					label[fields[i+1]] = curLabel
					uuid[fields[i+1]] = curUUID
				}
			}
		}
	}
}

// statfs reports total/used/free bytes for a mountpoint.
func statfs(path string) (total, used, free uint64, err error) {
	var st syscall.Statfs_t
	if err = syscall.Statfs(path, &st); err != nil {
		return 0, 0, 0, err
	}
	bsize := uint64(st.Bsize)
	total = st.Blocks * bsize
	free = st.Bavail * bsize
	used = total - (st.Bfree * bsize)
	return total, used, free, nil
}

var topMu sync.Mutex

// TopPath returns a path where the top-level subvolume (id 5) of the btrfs
// filesystem mounted at mountpoint is reachable. It reuses an existing
// subvolid=5 mount, or mounts one at PrivateRoot/<uuid>.
func TopPath(mountpoint string) (string, error) {
	topMu.Lock()
	defer topMu.Unlock()

	all, err := diskutil.AllMounts()
	if err != nil {
		return "", err
	}
	var target diskutil.MountPoint
	found := false
	for _, m := range all {
		if m.Mountpoint == mountpoint && m.FSType == "btrfs" {
			target, found = m, true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("%s is not a mounted btrfs filesystem", mountpoint)
	}
	for _, m := range all {
		if m.FSType == "btrfs" && m.FSKey() == target.FSKey() && m.OptionValue("subvolid") == "5" {
			return m.Mountpoint, nil
		}
	}

	dir := filepath.Join(diskutil.PrivateRoot, strings.ReplaceAll(strings.TrimPrefix(target.FSKey(), "/"), "/", "_"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	out, err := exec.Command("mount", "-t", "btrfs", "-o", "subvolid=5", target.Device, dir).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("mount top-level subvolume of %s: %w: %s", target.Device, err, strings.TrimSpace(string(out)))
	}
	return dir, nil
}

// UnmountPrivate unmounts every mount snapmgr made under PrivateRoot, so
// it never blocks Unraid from stopping the array.
func UnmountPrivate() {
	topMu.Lock()
	defer topMu.Unlock()
	all, _ := diskutil.AllMounts()
	for _, m := range all {
		if m.IsPrivate() {
			if out, err := exec.Command("umount", m.Mountpoint).CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "umount %s: %v: %s\n", m.Mountpoint, err, strings.TrimSpace(string(out)))
				continue
			}
			_ = os.Remove(m.Mountpoint)
		}
	}
}

// ListSubvolumes lists every subvolume (and snapshot) of the btrfs
// filesystem mounted at mountpoint, however that mount was made.
func ListSubvolumes(mountpoint string) ([]Subvolume, error) {
	top, err := TopPath(mountpoint)
	if err != nil {
		return nil, err
	}
	// Paths from `subvolume list` are relative to id 5 when run on it.
	out, err := runBtrfs("subvolume", "list", "-p", "-q", "-u", "-R", top) // -R: received_uuid
	if err != nil {
		return nil, err
	}

	// The host's own mounts of this fs, for VisiblePath.
	var visible []diskutil.MountPoint
	if all, err := diskutil.AllMounts(); err == nil {
		var key string
		for _, m := range all {
			if m.Mountpoint == top {
				key = m.FSKey()
			}
		}
		for _, m := range all {
			if m.FSType == "btrfs" && !m.IsPrivate() && m.FSKey() == key {
				visible = append(visible, m)
			}
		}
	}

	var subs []Subvolume
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		sv, err := parseSubvolumeLine(line)
		if err != nil {
			continue // skip unparseable lines rather than failing the whole list
		}
		sv.AbsPath = filepath.Join(top, sv.Path)
		sv.VisiblePath = visiblePath(sv.Path, visible)
		sv.IsSnapshot = sv.ParentUUID != "" && sv.ParentUUID != "-"
		subs = append(subs, sv)
	}
	return subs, nil
}

// visiblePath maps a top-level-relative subvolume path onto the host's own
// mounts, e.g. "appdata/plex" on a mount of subvol=/appdata at /mnt/cache
// becomes /mnt/cache/plex. Empty if no host mount covers it.
func visiblePath(svPath string, mounts []diskutil.MountPoint) string {
	for _, m := range mounts {
		sub := strings.Trim(m.OptionValue("subvol"), "/")
		switch {
		case sub == "":
			if m.OptionValue("subvolid") == "5" || !m.HasOption("subvolid") {
				return filepath.Join(m.Mountpoint, svPath)
			}
		case svPath == sub:
			return m.Mountpoint
		case strings.HasPrefix(svPath, sub+"/"):
			return filepath.Join(m.Mountpoint, strings.TrimPrefix(svPath, sub+"/"))
		}
	}
	return ""
}

// parseSubvolumeLine parses one line of `btrfs subvolume list -p -q -u`
// output, e.g.:
//
//	ID 257 gen 15 top level 5 parent 5 puuid 3c9c...  uuid a1b2... path snapshots/data-2026-07-01
func parseSubvolumeLine(line string) (Subvolume, error) {
	fields := strings.Fields(line)
	sv := Subvolume{}
	i := 0
	next := func() (string, bool) {
		if i < len(fields) {
			v := fields[i]
			i++
			return v, true
		}
		return "", false
	}
	for i < len(fields) {
		key, ok := next()
		if !ok {
			break
		}
		switch key {
		case "ID":
			v, _ := next()
			sv.ID, _ = strconv.Atoi(v)
		case "gen":
			_, _ = next() // generation, not currently surfaced
		case "cgen":
			_, _ = next()
		case "top":
			_, _ = next() // "level"
			v, _ := next()
			sv.TopLevel, _ = strconv.Atoi(v)
		case "parent":
			v, _ := next()
			sv.ParentID, _ = strconv.Atoi(v)
		case "puuid", "parent_uuid": // older / newer btrfs-progs
			v, _ := next()
			sv.ParentUUID = v
		case "uuid":
			v, _ := next()
			sv.UUID = v
		case "ruuid", "received_uuid":
			v, _ := next()
			sv.Received = v != "" && v != "-"
		case "path":
			sv.Path = strings.Join(fields[i:], " ")
			i = len(fields)
		default:
			// Unknown token; skip one value to stay roughly in sync.
			_, _ = next()
		}
	}
	if sv.Path == "" {
		return sv, fmt.Errorf("no path parsed from line: %q", line)
	}
	return sv, nil
}

// CreateSnapshot creates a snapshot of sourceAbsPath at destAbsPath.
// If readonly is true, the snapshot is created read-only (-r).
func CreateSnapshot(sourceAbsPath, destAbsPath string, readonly bool) error {
	args := []string{"subvolume", "snapshot"}
	if readonly {
		args = append(args, "-r")
	}
	args = append(args, sourceAbsPath, destAbsPath)
	_, err := runBtrfs(args...)
	return err
}

// SnapshotDir is the folder, at the top level of each filesystem, that
// holds all snapshots: SnapshotDir/<source path>/<timestamp>.
const SnapshotDir = ".snapshots"

// EnsureSnapshotDir returns top/.snapshots/<rel>, creating .snapshots as
// a subvolume and <rel> as plain folders when missing.
func EnsureSnapshotDir(top, rel string) (string, error) {
	if rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("bad subvolume path %q", rel)
	}
	if rel == SnapshotDir || strings.HasPrefix(rel, SnapshotDir+"/") {
		return "", fmt.Errorf("can't snapshot inside %s", SnapshotDir)
	}
	store := filepath.Join(top, SnapshotDir)
	if _, err := os.Lstat(store); os.IsNotExist(err) {
		if err := CreateSubvolume(store); err != nil {
			return "", err
		}
	}
	dir := filepath.Join(store, rel)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

// SnapshotToStore snapshots src (a path under top) into
// top/.snapshots/<path of src>/<timestamp> and returns the new path.
// .snapshots is created as a subvolume the first time, so snapshots of
// the top level don't pull it in.
func SnapshotToStore(top, src string, readonly bool) (string, error) {
	rel, err := filepath.Rel(top, src)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%s is not a subvolume under %s", src, top)
	}
	dir, err := EnsureSnapshotDir(top, rel)
	if err != nil {
		return "", err
	}
	// manual_ sets these apart from scheduled autosnap_ ones (never pruned).
	dest := filepath.Join(dir, "manual_"+time.Now().Format("2006-01-02_15-04-05"))
	if err := CreateSnapshot(src, dest, readonly); err != nil {
		return "", err
	}
	return dest, nil
}

// DeleteSubvolume deletes (destroys) a subvolume or snapshot at absPath.
func DeleteSubvolume(absPath string) error {
	_, err := runBtrfs("subvolume", "delete", absPath)
	return err
}

// RenameSubvolume renames/moves a subvolume within the same filesystem.
// Btrfs subvolumes behave like directories for rename purposes, so a plain
// rename(2) works as long as source and destination stay on the same
// filesystem.
func RenameSubvolume(oldAbsPath, newAbsPath string) error {
	if _, err := os.Stat(filepath.Dir(newAbsPath)); err != nil {
		return fmt.Errorf("destination directory does not exist: %w", err)
	}
	return os.Rename(oldAbsPath, newAbsPath)
}

// Show returns raw `btrfs subvolume show` output for a path, useful for a
// details view (shows flags like readonly, received UUID, snapshot lineage).
func Show(absPath string) (string, error) {
	return runBtrfs("subvolume", "show", absPath)
}

// CreateSubvolume creates a brand new, empty subvolume at absPath (as
// opposed to CreateSnapshot, which creates one from an existing source).
func CreateSubvolume(absPath string) error {
	_, err := runBtrfs("subvolume", "create", absPath)
	return err
}

// SetDefaultSubvolume changes which subvolume ID mounts by default when the
// filesystem is mounted without an explicit subvol/subvolid option.
func SetDefaultSubvolume(mountpoint string, id int) error {
	_, err := runBtrfs("subvolume", "set-default", strconv.Itoa(id), mountpoint)
	return err
}

// Property is one btrfs property of a path. Type is the btrfs object type
// it belongs to: "subvol" (ro), "filesystem" (label) or "inode"
// (compression). The same path can carry properties of several types.
type Property struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Value       string   `json:"value"`
	Choices     []string `json:"choices,omitempty"`
}

var propTypes = []string{"subvol", "filesystem", "inode"}

var propChoices = map[string][]string{
	"ro":          {"true", "false"},
	"compression": {"", "zstd", "zlib", "lzo", "none"},
}

// ListProperties returns every property btrfs knows for absPath, across
// all object types that apply to it.
func ListProperties(absPath string) ([]Property, error) {
	var props []Property
	var firstErr error
	for _, t := range propTypes {
		out, err := runBtrfs("property", "list", "-t", t, absPath)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue // type doesn't apply to this path
		}
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			name := fields[0]
			// Unset values (e.g. no compression) print nothing.
			value, _ := GetProperty(absPath, t, name)
			props = append(props, Property{
				Name:        name,
				Type:        t,
				Description: strings.Join(fields[1:], " "),
				Value:       value,
				Choices:     propChoices[name],
			})
		}
	}
	if props == nil && firstErr != nil {
		return nil, firstErr
	}
	return props, nil
}

// GetProperty returns the current value of one property of type t.
func GetProperty(absPath, t, name string) (string, error) {
	out, err := runBtrfs("property", "get", "-t", t, absPath, name)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(out)
	if idx := strings.Index(line, "="); idx != -1 {
		return line[idx+1:], nil
	}
	return line, nil
}

// SetProperty sets one property of type t, e.g. ("subvol", "ro", "true").
// An empty value clears it (e.g. compression back to the mount default).
func SetProperty(absPath, t, name, value string) error {
	_, err := runBtrfs("property", "set", "-t", t, absPath, name, value)
	return err
}

// ConvertToSubvolume turns the plain folder at path into a subvolume with
// the same name and contents. Data is reflinked (no extra space). On any
// failure before the swap, the original folder is left untouched. The
// original is kept at the returned path for the user to check and delete.
func ConvertToSubvolume(path string) (string, error) {
	if err := diskutil.CheckPlainFolder(path); err != nil {
		return "", err
	}
	tmp, old := path+".snapmgr-new", path+".snapmgr-old"
	if err := CreateSubvolume(tmp); err != nil {
		return "", err
	}
	if err := diskutil.CopyContents(path, tmp, "always"); err != nil {
		_ = DeleteSubvolume(tmp)
		return "", fmt.Errorf("copy failed, nothing changed: %w", err)
	}
	if err := os.Rename(path, old); err != nil {
		_ = DeleteSubvolume(tmp)
		return "", fmt.Errorf("could not move folder aside, nothing changed: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Rename(old, path)
		_ = DeleteSubvolume(tmp)
		return "", fmt.Errorf("could not swap in subvolume, folder restored: %w", err)
	}
	return old, nil
}
