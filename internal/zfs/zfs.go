// Package zfs wraps the `zfs` and `zpool` command line tools to discover
// and manage zfs pools, datasets, and snapshots.
package zfs

import (
	"bytes"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// Pool describes one zpool.
type Pool struct {
	Name   string `json:"name"`
	Health string `json:"health"`
	Size   uint64 `json:"size"`
	Alloc  uint64 `json:"alloc"`
	Free   uint64 `json:"free"`
}

// Dataset describes one zfs filesystem dataset.
type Dataset struct {
	Name       string `json:"name"`
	Pool       string `json:"pool"`
	Used       uint64 `json:"used"`
	Avail      uint64 `json:"avail"`
	Refer      uint64 `json:"refer"`
	Mountpoint string `json:"mountpoint"`
}

// Snapshot describes one zfs snapshot.
type Snapshot struct {
	Name     string `json:"name"` // full name: pool/dataset@snap
	Dataset  string `json:"dataset"`
	Snap     string `json:"snap"`
	Used     uint64 `json:"used"`
	Refer    uint64 `json:"refer"`
	Creation int64  `json:"creation"` // unix seconds
}

func run(bin string, args ...string) (string, error) {
	cmd := exec.Command(bin, args...)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", bin, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

func parseUint(s string) uint64 {
	v, _ := strconv.ParseUint(s, 10, 64)
	return v
}

func parseInt64(s string) int64 {
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}

// ListPools returns every imported zpool.
func ListPools() ([]Pool, error) {
	out, err := run("zpool", "list", "-Hp", "-o", "name,size,alloc,free,health")
	if err != nil {
		return nil, err
	}
	var pools []Pool
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 5 {
			continue
		}
		pools = append(pools, Pool{
			Name:   f[0],
			Size:   parseUint(f[1]),
			Alloc:  parseUint(f[2]),
			Free:   parseUint(f[3]),
			Health: f[4],
		})
	}
	return pools, nil
}

// ListDatasets returns every zfs filesystem dataset (excludes zvols and
// snapshots).
func ListDatasets() ([]Dataset, error) {
	out, err := run("zfs", "list", "-Hp", "-t", "filesystem", "-o", "name,used,avail,referenced,mountpoint")
	if err != nil {
		return nil, err
	}
	var datasets []Dataset
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 5 {
			continue
		}
		pool := f[0]
		if idx := strings.Index(pool, "/"); idx != -1 {
			pool = pool[:idx]
		}
		datasets = append(datasets, Dataset{
			Name:       f[0],
			Pool:       pool,
			Used:       parseUint(f[1]),
			Avail:      parseUint(f[2]),
			Refer:      parseUint(f[3]),
			Mountpoint: f[4],
		})
	}
	return datasets, nil
}

// ListSnapshots returns snapshots. If dataset is non-empty, results are
// restricted to that dataset (non-recursive); otherwise every snapshot on
// the system is returned.
func ListSnapshots(dataset string) ([]Snapshot, error) {
	args := []string{"list", "-Hp", "-t", "snapshot", "-o", "name,used,referenced,creation"}
	if dataset != "" {
		args = append(args, dataset)
	}
	out, err := run("zfs", args...)
	if err != nil {
		// zfs exits non-zero (and prints "no datasets available") when a
		// dataset has zero snapshots; treat that as an empty list.
		if strings.Contains(err.Error(), "no datasets available") {
			return nil, nil
		}
		return nil, err
	}
	var snaps []Snapshot
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 4 {
			continue
		}
		name := f[0]
		ds, snap := name, ""
		if idx := strings.Index(name, "@"); idx != -1 {
			ds, snap = name[:idx], name[idx+1:]
		}
		snaps = append(snaps, Snapshot{
			Name:     name,
			Dataset:  ds,
			Snap:     snap,
			Used:     parseUint(f[1]),
			Refer:    parseUint(f[2]),
			Creation: parseInt64(f[3]),
		})
	}
	return snaps, nil
}

// CreateSnapshot creates dataset@name. If recursive is true, all descendant
// datasets are snapshotted atomically as well (-r).
func CreateSnapshot(dataset, name string, recursive bool) error {
	args := []string{"snapshot"}
	if recursive {
		args = append(args, "-r")
	}
	args = append(args, fmt.Sprintf("%s@%s", dataset, name))
	_, err := run("zfs", args...)
	return err
}

// DeleteSnapshot destroys a single snapshot by its full name
// (pool/dataset@snap). Recursive destroy is intentionally not exposed here
// to avoid accidentally wiping out a whole snapshot tree from the UI.
func DeleteSnapshot(fullName string) error {
	if !strings.Contains(fullName, "@") {
		return fmt.Errorf("refusing to destroy %q: not a snapshot name", fullName)
	}
	_, err := run("zfs", "destroy", fullName)
	return err
}

// RenameSnapshot renames a snapshot from oldFullName to newFullName. Both
// must be full names on the same dataset (pool/dataset@old ->
// pool/dataset@new).
func RenameSnapshot(oldFullName, newFullName string) error {
	if !strings.Contains(oldFullName, "@") || !strings.Contains(newFullName, "@") {
		return fmt.Errorf("both names must be snapshot names (dataset@snap)")
	}
	_, err := run("zfs", "rename", oldFullName, newFullName)
	return err
}

// CreateDataset creates a new zfs filesystem dataset. props is applied via
// repeated -o flags (e.g. {"quota": "10G", "compression": "zstd"}); pass an
// empty map for no initial properties. Parent datasets are created
// automatically (-p) so e.g. "tank/apps/newthing" works even if
// "tank/apps" doesn't exist yet.
func CreateDataset(name string, props map[string]string) error {
	if strings.Contains(name, "@") {
		return fmt.Errorf("refusing to create %q: looks like a snapshot name", name)
	}
	args := []string{"create", "-p"}
	for k, v := range props {
		args = append(args, "-o", fmt.Sprintf("%s=%s", k, v))
	}
	args = append(args, name)
	_, err := run("zfs", args...)
	return err
}

// DeleteDataset destroys a single dataset (non-recursive, no -r/-R). zfs
// itself will refuse if the dataset has child datasets or snapshots, which
// is deliberately left as a hard stop rather than something this tool
// papers over with a recursive flag.
func DeleteDataset(name string) error {
	if strings.Contains(name, "@") {
		return fmt.Errorf("refusing to destroy %q: use DeleteSnapshot for snapshots", name)
	}
	_, err := run("zfs", "destroy", name)
	return err
}

// RenameDataset renames/moves a dataset from oldName to newName.
func RenameDataset(oldName, newName string) error {
	if strings.Contains(oldName, "@") || strings.Contains(newName, "@") {
		return fmt.Errorf("refusing to rename %q -> %q: use RenameSnapshot for snapshots", oldName, newName)
	}
	_, err := run("zfs", "rename", oldName, newName)
	return err
}

// Property describes one zfs dataset or pool property.
type Property struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Source string `json:"source"`
	// Editable is false for read-only stats and for properties zfs only
	// accepts at creation time.
	Editable bool     `json:"editable"`
	Choices  []string `json:"choices,omitempty"`
}

var onOff = []string{"on", "off"}

// choices are suggested values for common properties; any value can still
// be typed in.
var choices = map[string][]string{
	"compression":        {"on", "off", "lz4", "zstd", "zstd-fast", "gzip", "zle", "lzjb"},
	"atime":              onOff,
	"relatime":           onOff,
	"readonly":           onOff,
	"exec":               onOff,
	"setuid":             onOff,
	"devices":            onOff,
	"overlay":            onOff,
	"vscan":              onOff,
	"nbmand":             onOff,
	"zoned":              onOff,
	"sync":               {"standard", "always", "disabled"},
	"xattr":              {"sa", "on", "off", "dir"},
	"acltype":            {"off", "posix", "nfsv4"},
	"aclinherit":         {"discard", "noallow", "restricted", "passthrough", "passthrough-x"},
	"aclmode":            {"discard", "groupmask", "passthrough", "restricted"},
	"recordsize":         {"4K", "8K", "16K", "32K", "64K", "128K", "256K", "512K", "1M", "2M", "4M", "8M", "16M"},
	"logbias":            {"latency", "throughput"},
	"primarycache":       {"all", "metadata", "none"},
	"secondarycache":     {"all", "metadata", "none"},
	"dedup":              {"off", "on", "verify", "sha256", "sha512", "skein", "blake3"},
	"checksum":           {"on", "off", "fletcher4", "sha256", "sha512", "skein", "edonr", "blake3"},
	"snapdir":            {"hidden", "visible", "disabled"},
	"canmount":           {"on", "off", "noauto"},
	"redundant_metadata": {"all", "most", "some", "none"},
	"dnodesize":          {"legacy", "auto", "1k", "2k", "4k", "8k", "16k"},
	"copies":             {"1", "2", "3"},
	"quota":              {"none"},
	"refquota":           {"none"},
	"reservation":        {"none"},
	"refreservation":     {"none", "auto"},
	"mountpoint":         {"none", "legacy"},
	"direct":             {"disabled", "standard", "always"},
	"sharenfs":           onOff,
	"sharesmb":           onOff,
	// pool
	"autoexpand":    onOff,
	"autoreplace":   onOff,
	"autotrim":      onOff,
	"listsnapshots": onOff,
	"multihost":     onOff,
	"delegation":    onOff,
	"failmode":      {"wait", "continue", "panic"},
}

// poolSettable lists the zpool properties `zpool set` accepts on an
// existing pool (plus feature@... while still disabled).
var poolSettable = map[string]bool{
	"autoexpand": true, "autoreplace": true, "autotrim": true, "bootfs": true,
	"cachefile": true, "comment": true, "compatibility": true, "dedup_table_quota": true,
	"delegation": true, "failmode": true, "listsnapshots": true, "multihost": true,
}

// createOnly lists dataset properties zfs only accepts at creation time.
var createOnly = map[string]bool{
	"encryption": true, "keyformat": true, "pbkdf2iters": true, "casesensitivity": true,
	"normalization": true, "utf8only": true, "volblocksize": true,
}

// parseGet reads `zfs get`/`zpool get -H -o property,value,source` output.
func parseGet(out string, editable func(name, value, source string) bool) []Property {
	var props []Property
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 3 {
			continue
		}
		props = append(props, Property{
			Name:     f[0],
			Value:    f[1],
			Source:   f[2],
			Editable: editable(f[0], f[1], f[2]),
			Choices:  choices[f[0]],
		})
	}
	return props
}

// GetProperties returns every property zfs reports for name (dataset,
// snapshot, or volume), built-in and user properties alike. Values are
// human-readable (10G, none), the form `zfs set` takes back.
func GetProperties(name string) ([]Property, error) {
	out, err := run("zfs", "get", "-H", "-o", "property,value,source", "all", name)
	if err != nil {
		return nil, err
	}
	return parseGet(out, func(name, _, source string) bool { return source != "-" && !createOnly[name] }), nil
}

// GetPoolProperties returns every property of a pool, including features.
func GetPoolProperties(pool string) ([]Property, error) {
	out, err := run("zpool", "get", "-H", "-o", "property,value,source", "all", pool)
	if err != nil {
		return nil, err
	}
	props := parseGet(out, func(name, value, _ string) bool {
		if strings.HasPrefix(name, "feature@") {
			return value == "disabled"
		}
		return poolSettable[name]
	})
	for i := range props {
		if strings.HasPrefix(props[i].Name, "feature@") && props[i].Editable {
			props[i].Choices = []string{"enabled"}
		}
	}
	return props, nil
}

// SetPoolProperty runs `zpool set property=value pool`.
func SetPoolProperty(pool, property, value string) error {
	_, err := run("zpool", "set", fmt.Sprintf("%s=%s", property, value), pool)
	return err
}

// SetProperty sets a single property on a dataset/snapshot/volume, e.g.
// SetProperty("tank/apps", "compression", "zstd").
func SetProperty(name, property, value string) error {
	_, err := run("zfs", "set", fmt.Sprintf("%s=%s", property, value), name)
	return err
}

// InheritProperty clears a locally-set property so it goes back to
// inheriting from its parent (or the system default). If recursive is
// true, the same is applied to all descendant datasets (-r).
func InheritProperty(name, property string, recursive bool) error {
	args := []string{"inherit"}
	if recursive {
		args = append(args, "-r")
	}
	args = append(args, property, name)
	_, err := run("zfs", args...)
	return err
}
