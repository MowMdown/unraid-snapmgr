// Package btrfs wraps the `btrfs` command line tool to discover and manage
// btrfs filesystems, subvolumes, and snapshots.
//
// Assumption: each btrfs filesystem is mounted at its top-level subvolume
// (id 5) -- i.e. mounted without a `subvol=`/`subvolid=` option pointing
// elsewhere. This is the default/common case for whole-disk btrfs mounts
// on Unraid. Under this assumption, the "path" reported by
// `btrfs subvolume list` is already relative to the mountpoint.
package btrfs

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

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
	Path       string `json:"path"` // relative to the filesystem's top-level subvolume (id 5), always -- see ListSubvolumes
	AbsPath    string `json:"absPath"`   // full path on disk; empty when !Reachable
	IsSnapshot bool   `json:"isSnapshot"`
	// Reachable is false when this subvolume isn't nested under the
	// mountpoint that was queried -- e.g. mountpoint is "/" (subvol=@) and
	// this subvolume is a sibling like "@home" or "@binpkgs", which simply
	// isn't reachable as a path under "/" at all. AbsPath is empty and no
	// action (properties, snapshot, delete, ...) can be performed on it
	// from this mount; mounting the filesystem's top-level subvolume (id
	// 5) elsewhere is the only way to reach it.
	Reachable bool `json:"reachable"`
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

// ListSubvolumes lists every subvolume on the filesystem mounted at
// mountpoint, including plain subvolumes and snapshots.
//
// `btrfs subvolume list` always reports each subvolume's Path relative to
// the filesystem's top-level subvolume (id 5), regardless of what's
// actually mounted at mountpoint. If mountpoint IS the top-level subvolume,
// Path is already what we want. But if mountpoint is itself some other
// subvolume (e.g. "/" mounted via subvol=@ in a root-on-btrfs layout),
// Path needs to be translated relative to that subvolume instead -- and
// any listed subvolume that isn't nested under it (a sibling, like @home
// or @binpkgs when mounted as subvol=@) has no real path under mountpoint
// at all, and is marked Reachable=false rather than given a bogus AbsPath.
func ListSubvolumes(mountpoint string) ([]Subvolume, error) {
	out, err := runBtrfs("subvolume", "list", "-p", "-q", "-u", mountpoint)
	if err != nil {
		return nil, err
	}

	// mountSubvolPath is the path (relative to the top-level subvolume) of
	// whatever subvolume is actually mounted at mountpoint. Empty string
	// means mountpoint is the top-level subvolume itself.
	mountSubvolPath := ""
	var currentDevice string
	if m, ok, _ := diskutil.FindMount(mountpoint); ok {
		currentDevice = m.Device
		if sv := m.OptionValue("subvol"); sv != "" {
			mountSubvolPath = strings.Trim(sv, "/")
		}
	}

	// Fetch all mounts on the system so we can cross-reference siblings
	allMounts, _ := diskutil.AllMounts()
	var deviceMounts []diskutil.MountPoint
	for _, am := range allMounts {
		if am.Device == currentDevice && am.FSType == "btrfs" {
			deviceMounts = append(deviceMounts, am)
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
		switch {
			case mountSubvolPath == "":
				// mountpoint is the top-level subvolume; every reported path
				// resolves directly underneath it.
				sv.AbsPath = filepath.Join(mountpoint, sv.Path)
				sv.Reachable = true
			case sv.Path == mountSubvolPath:
				// This is the subvolume mounted at mountpoint itself.
				sv.AbsPath = mountpoint
				sv.Reachable = true
			case strings.HasPrefix(sv.Path, mountSubvolPath+"/"):
				// Nested under the mounted subvolume -- reachable at
				// mountpoint plus whatever's left of the path.
				sv.AbsPath = filepath.Join(mountpoint, strings.TrimPrefix(sv.Path, mountSubvolPath+"/"))
				sv.Reachable = true
			default:
				// A sibling subvolume (or a descendant of a different
				// sibling) -- there's no real filesystem path to it from
				// mountpoint at all, by default.
				sv.AbsPath = ""
				sv.Reachable = false

				// Check if this sibling subvolume (or its descendant) is explicitly mounted elsewhere
				for _, dm := range deviceMounts {
					dmSubvol := strings.Trim(dm.OptionValue("subvol"), "/")
					if dmSubvol == "" {
						continue
					}

					// Match either by strict path or by explicit subvolid
					if sv.Path == dmSubvol || dm.OptionValue("subvolid") == strconv.Itoa(sv.ID) {
						sv.AbsPath = dm.Mountpoint
						sv.Reachable = true
						break
					} else if strings.HasPrefix(sv.Path, dmSubvol+"/") {
						sv.AbsPath = filepath.Join(dm.Mountpoint, strings.TrimPrefix(sv.Path, dmSubvol+"/"))
						sv.Reachable = true
						break
					}
				}
		}
		sv.IsSnapshot = sv.ParentUUID != "" && sv.ParentUUID != "-"
		subs = append(subs, sv)
	}
	return subs, nil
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
		case "puuid":
			v, _ := next()
			sv.ParentUUID = v
		case "uuid":
			v, _ := next()
			sv.UUID = v
		case "ruuid":
			_, _ = next()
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

// Property describes one btrfs property applicable to a subvolume: its
// name, a human-readable description (from `property list`), and its
// current value (from `property get`, best-effort -- left blank if the
// property isn't applicable/set on this particular object).
type Property struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Value       string `json:"value"`
}

// ListProperties returns every property applicable to absPath (typically
// "ro" and "compression" for a plain subvolume, plus "label" for the
// filesystem's top-level subvolume) along with its current value.
func ListProperties(absPath string) ([]Property, error) {
	out, err := runBtrfs("property", "list", absPath)
	if err != nil {
		return nil, err
	}
	var props []Property
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		name := fields[0]
		desc := ""
		if len(fields) > 1 {
			desc = strings.Join(fields[1:], " ")
		}
		// Best-effort: if get fails (e.g. property genuinely unset), leave
		// value blank rather than failing the whole listing.
		value, _ := GetProperty(absPath, name)
		props = append(props, Property{Name: name, Description: desc, Value: value})
	}
	return props, nil
}

// GetProperty returns the current value of a single named property.
func GetProperty(absPath, name string) (string, error) {
	out, err := runBtrfs("property", "get", absPath, name)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(out)
	if idx := strings.Index(line, "="); idx != -1 {
		return line[idx+1:], nil
	}
	return line, nil
}

// SetProperty sets a named property on a subvolume, e.g.
// SetProperty(path, "ro", "true") or SetProperty(path, "compression", "zstd").
func SetProperty(absPath, name, value string) error {
	_, err := runBtrfs("property", "set", absPath, name, value)
	return err
}
