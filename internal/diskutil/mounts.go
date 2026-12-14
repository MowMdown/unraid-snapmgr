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
	UUID       string // filesystem UUID; shared by every mount of one btrfs fs
}

// PrivateRoot is where snapmgr mounts btrfs top-level subvolumes it needs
// but the host hasn't mounted. Mounts under it are never shown to users.
const PrivateRoot = "/run/snapmgr"

// IsPrivate reports whether m is one of snapmgr's own mounts.
func (m MountPoint) IsPrivate() bool {
	return strings.HasPrefix(m.Mountpoint, PrivateRoot+"/")
}

// FSKey identifies the filesystem behind a mount: its UUID, or the device
// when findmnt didn't report one.
func (m MountPoint) FSKey() string {
	if m.UUID != "" {
		return m.UUID
	}
	return m.Device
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
		UUID    string `json:"uuid"`
	} `json:"filesystems"`
}

// readMounts parses findmnt output into a slice of MountPoint.
// If fstype is provided (e.g., "btrfs" or "zfs"), it filters at the system level.
func readMounts(fstype string) ([]MountPoint, error) {
	args := []string{"--json", "--list", "-o", "TARGET,SOURCE,FSTYPE,OPTIONS,UUID"}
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
			UUID:       fs.UUID,
		})
	}
	return mounts, nil
}

// AllMounts exposes the raw list of mounts for cross-referencing
// across sibling subvolumes.
func AllMounts() ([]MountPoint, error) {
	return readMounts("")
}

// ListBtrfsRoots returns one user-visible mount per btrfs filesystem
// (deduplicated by UUID), preferring a top-level (subvolid=5) mount when
// the host has one. snapmgr's own private mounts are skipped.
func ListBtrfsRoots() ([]MountPoint, error) {
	all, err := readMounts("btrfs")
	if err != nil {
		return nil, err
	}

	best := map[string]MountPoint{}
	for _, m := range all {
		if m.IsPrivate() {
			continue
		}
		existing, ok := best[m.FSKey()]
		if !ok || (m.OptionValue("subvolid") == "5" && existing.OptionValue("subvolid") != "5") {
			best[m.FSKey()] = m
		}
	}

	var out []MountPoint
	for _, m := range best {
		out = append(out, m)
	}
	// Map order is random; sort for a stable sidebar.
	sort.Slice(out, func(i, j int) bool { return out[i].Mountpoint < out[j].Mountpoint })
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
