package diskutil

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Folder is one directory inside a path, for the convert picker.
type Folder struct {
	Name string `json:"name"`
	// Mount is true when the folder is a different filesystem, zfs
	// dataset or btrfs subvolume than its parent (it already is one).
	Mount bool `json:"mount"`
}

// ListFolders returns the subdirectories of dir (symlinks skipped).
func ListFolders(dir string) ([]Folder, error) {
	var parent syscall.Stat_t
	if err := syscall.Stat(dir, &parent); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	btrfsDir := onBtrfs(dir)
	out := []Folder{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		var st syscall.Stat_t
		if err := syscall.Lstat(filepath.Join(dir, e.Name()), &st); err != nil {
			continue
		}
		out = append(out, Folder{Name: e.Name(), Mount: st.Dev != parent.Dev || (btrfsDir && st.Ino == btrfsSubvolIno)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// A btrfs subvolume's root directory is always inode 256. Other
// filesystems (zfs) can give a plain folder that number too, so only
// trust it on btrfs.
const btrfsSubvolIno = 256

func onBtrfs(path string) bool {
	var st syscall.Statfs_t
	return syscall.Statfs(path, &st) == nil && uint32(st.Type) == 0x9123683E
}

// CheckPlainFolder makes sure path is an ordinary directory: not a
// symlink, not already a mount/subvolume, with nothing mounted inside it.
func CheckPlainFolder(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", path)
	}
	var st, parent syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return err
	}
	if err := syscall.Stat(filepath.Dir(path), &parent); err != nil {
		return err
	}
	if st.Dev != parent.Dev || (onBtrfs(path) && st.Ino == btrfsSubvolIno) {
		return fmt.Errorf("%s already is a subvolume, dataset or mount", path)
	}
	mounts, err := AllMounts()
	if err != nil {
		return err
	}
	for _, m := range mounts {
		if strings.HasPrefix(m.Mountpoint, path+"/") {
			return fmt.Errorf("%s is mounted inside %s; unmount it first", m.Mountpoint, path)
		}
	}
	for _, p := range []string{path + ".snapmgr-new", path + ".snapmgr-old"} {
		if _, err := os.Lstat(p); err == nil {
			return fmt.Errorf("%s exists (left from an earlier convert?); remove it first", p)
		}
	}
	return nil
}

// CopyContents copies everything in src into the existing directory dst,
// keeping owners, modes, times, xattrs, ACLs and hard links. reflink is
// "always" (btrfs, same fs) or "auto" (zfs block cloning if available).
// The attributes of src itself are copied onto dst too.
func CopyContents(src, dst, reflink string) error {
	if err := run("cp", "-a", "--reflink="+reflink, src+"/.", dst+"/"); err != nil {
		return err
	}
	_ = run("chown", "--reference="+src, dst)
	_ = run("chmod", "--reference="+src, dst)
	_ = run("touch", "--reference="+src, dst)
	return nil
}

// DirSize returns the apparent size of a tree in bytes.
func DirSize(path string) (uint64, error) {
	out, err := exec.Command("du", "-sb", path).Output()
	if err != nil {
		return 0, fmt.Errorf("du %s: %w", path, err)
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return 0, errors.New("du: no output")
	}
	return strconv.ParseUint(f[0], 10, 64)
}

// RemoveTree deletes a tree (the old copy after a convert).
func RemoveTree(path string) error {
	return run("rm", "-rf", "--one-file-system", path)
}

func run(name string, args ...string) error {
	var stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
