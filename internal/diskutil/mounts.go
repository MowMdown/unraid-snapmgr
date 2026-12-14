// Package diskutil provides helpers for discovering mounted filesystems
// on the host by reading the system's mount table.
package diskutil

import (
	"encoding/json"
	"os/exec"
	"sort"
	"strings"
)

// MountPoint represents a single mounted filesystem.
type MountPoint struct {
	Device     string
	Mountpoint string
	FSType     string
	Options    string
}

// HasOption reports whether the mount options contain the given key,
// or key=value pair (pass "subvolid=5" to match exactly, or "subvolid"
// to match any value).
func (m MountPoint) HasOption(key string) bool {
	for _, opt := range strings.Split(m.Options, ",") {
		if opt == key {
			return true
		}
		if strings.HasPrefix(opt, key+"=") {
			return true
		}
	}
	return false
}

// OptionValue returns the value of a key=value mount option, if present.
func (m MountPoint) OptionValue(key string) string {
	for _, opt := range strings.Split(m.Options, ",") {
		if strings.HasPrefix(opt, key+"=") {
			return strings.TrimPrefix(opt, key+"=")
		}
	}
	return ""
}

// findmntOutput matches the JSON structure returned by findmnt --json
type findmntOutput struct {
	Filesystems []struct {
		Target  string `json:"target"`
		Source  string `json:"source"`
		FSType  string `json:"fstype"`
		Options string `json:"options"`
	} `json:"filesystems"`
}

// readMounts parses findmnt output into a slice of MountPoint.
// If fstype is provided (e.g., "btrfs" or "zfs"), it filters at the system level.
func readMounts(fstype string) ([]MountPoint, error) {
	args := []string{"--json"}
	if fstype != "" {
		args = append(args, "-t", fstype)
	}

	cmd := exec.Command("findmnt", args...)
	out, err := cmd.Output()
	if err != nil {
		// findmnt returns exit status 1 if no filesystems match the filter
		return nil, nil
	}

	var data findmntOutput
	if err := json.Unmarshal(out, &data); err != nil {
		return nil, err
	}

	var mounts []MountPoint
	for _, fs := range data.Filesystems {
		device := fs.Source
		// findmnt often appends the mounted subvolume to the device string
		// (e.g., /dev/nvme0n1p3[/@]). We strip the bracketed portion to
		// ensure the Device string strictly matches the block device.
		if idx := strings.Index(device, "["); idx != -1 {
			device = device[:idx]
		}

		mounts = append(mounts, MountPoint{
			Device:     device,
			Mountpoint: fs.Target,
			FSType:     fs.FSType,
			Options:    fs.Options,
		})
	}
	return mounts, nil
}

// AllMounts exposes the raw list of mounts for cross-referencing
// across sibling subvolumes.
func AllMounts() ([]MountPoint, error) {
	return readMounts("")
}

// ListBtrfsRoots returns one MountPoint per distinct btrfs device, preferring
// a mount that exposes the filesystem's top-level subvolume (id 5) when one
// exists, since that lets every subvolume resolve to a real path. When no
// such mount exists for a device (e.g. a root-on-btrfs layout where "/" is
// mounted via subvol=@ rather than the top level), we still fall back to
// whatever mount is available -- ListSubvolumes is responsible for working
// out, per subvolume, whether it's actually reachable as a real path under
// that mount (nested under it) or not (a sibling subvolume, e.g. @home or
// @binpkgs when mounted as subvol=@), rather than this function silently
// hiding the whole filesystem or producing bogus paths.
func ListBtrfsRoots() ([]MountPoint, error) {
	all, err := readMounts("btrfs")
	if err != nil {
		return nil, err
	}

	best := map[string]MountPoint{}
	for _, m := range all {
		existing, ok := best[m.Device]
		if !ok {
			best[m.Device] = m
			continue
		}
		if m.HasOption("subvolid=5") && !existing.HasOption("subvolid=5") {
			best[m.Device] = m
		}
	}

	var out []MountPoint
	for _, m := range best {
		out = append(out, m)
	}
	// best is a map, and Go deliberately randomizes map iteration order on
	// every range -- without sorting, the sidebar order would shuffle on
	// every single refresh (e.g. every tab switch). Sort by device for a
	// stable, predictable order.
	sort.Slice(out, func(i, j int) bool { return out[i].Device < out[j].Device })
	return out, nil
}

// FindMount returns the mount entry whose mountpoint exactly matches
// mountpoint, if any. Used to look up a mount's own options (e.g. its
// subvol= prefix) after the fact, given just the mountpoint string that
// crossed the HTTP API.
func FindMount(mountpoint string) (MountPoint, bool, error) {
	all, err := readMounts("")
	if err != nil {
		return MountPoint{}, false, err
	}
	for _, m := range all {
		if m.Mountpoint == mountpoint {
			return m, true, nil
		}
	}
	return MountPoint{}, false, nil
}

// ListZFSMounts returns every mounted zfs dataset (not zvols, those don't
// have a mountpoint here). Mostly useful as a cross-check; the zfs package
// primarily relies on `zfs list` for authoritative dataset info.
func ListZFSMounts() ([]MountPoint, error) {
	return readMounts("zfs")
}
