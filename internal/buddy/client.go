package buddy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client talks to a destination's snapmgr over SSH with our own key.
type Client struct {
	Dest Destination
}

// sshArgs are ssh's options (no host or remote command).
func (c Client) sshArgs() []string {
	ssh := []string{
		"-i", filepath.Join(KeyDir, "id_ed25519"),
		"-o", "IdentitiesOnly=yes",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=15",
		"-o", "ServerAliveInterval=30",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile=" + filepath.Join(KeyDir, "known_hosts"),
	}
	if c.Dest.Port > 0 {
		ssh = append(ssh, "-p", strconv.Itoa(c.Dest.Port))
	}
	return ssh
}

// Cmd builds the ssh command for one request.
func (c Client) Cmd(args ...string) *exec.Cmd {
	ssh := append(c.sshArgs(), "root@"+c.Dest.Host, "snapmgr")
	return exec.Command("ssh", append(ssh, args...)...)
}

func (c Client) call(out any, args ...string) error {
	cmd := c.Cmd(args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s: %s", c.Dest.Name, msg)
	}
	if out != nil {
		if err := json.Unmarshal(stdout.Bytes(), out); err != nil {
			return fmt.Errorf("%s: unexpected reply (is snapmgr set up there, with this server's key?): %q", c.Dest.Name, strings.TrimSpace(stdout.String()))
		}
	}
	return nil
}

// Info asks what the buddy offers and how much space we use there.
func (c Client) Info() (Info, error) {
	var i Info
	if err := c.call(&i, "info"); err != nil {
		return i, err
	}
	if i.Protocol != Protocol {
		return i, fmt.Errorf("%s runs a different snapmgr version (protocol %d, ours %d); update both ends", c.Dest.Name, i.Protocol, Protocol)
	}
	return i, nil
}

// Inventory lists everything the buddy stores for us.
func (c Client) Inventory() (Inventory, error) {
	var inv Inventory
	if err := c.call(&inv, "inventory"); err != nil {
		if strings.HasSuffix(err.Error(), "bad request") {
			return inv, fmt.Errorf("%s runs an older snapmgr that can't list backups; update it there", c.Dest.Name)
		}
		return inv, err
	}
	return inv, nil
}

// Mode is how a source of one kind gets to a buddy.
type Mode struct {
	Store string // where it lands there: zfs, btrfs or folder
	Rsync bool   // file copy instead of a native send stream
}

func (m Mode) String() string {
	switch {
	case !m.Rsync:
		return "native " + m.Store + " send"
	case m.Store == "folder":
		return "rsync + hardlink copies"
	}
	return "rsync + " + m.Store + " snapshots"
}

// ChooseMode picks the best way to send a zfs or btrfs source to a buddy
// offering info: native send if the types match, else rsync into a
// snapshotting store, else rsync with hardlinks.
func ChooseMode(kind string, i Info) (Mode, error) {
	switch {
	case kind == "zfs" && i.Zfs:
		return Mode{Store: "zfs"}, nil
	case kind == "btrfs" && i.Btrfs:
		return Mode{Store: "btrfs"}, nil
	case i.Zfs:
		return Mode{Store: "zfs", Rsync: true}, nil
	case i.Btrfs:
		return Mode{Store: "btrfs", Rsync: true}, nil
	case i.Folder:
		return Mode{Store: "folder", Rsync: true}, nil
	}
	return Mode{}, fmt.Errorf("%s isn't offering any storage", i.Buddy)
}

// sshCommand is the ssh program and options for rsync -e (rsync adds the host).
func (c Client) sshCommand() string {
	return "ssh " + strings.Join(c.sshArgs(), " ")
}

// Rsync copies the folder src (a read-only snapshot) to name/snap in store
// on the buddy. prev, if set, is the buddy's previous copy for hardlinks.
// exclude lists folders (relative to src) to leave out: nested sources
// that are sent on their own. Excluded paths are also kept on the far
// side, so a parent's copy never wipes a child's.
func (c Client) Rsync(store, name, snap, prev, src string, exclude []string) error {
	args := []string{"-aHAX", "--numeric-ids", "--delete", "--partial", "-e", c.sshCommand()}
	for _, e := range exclude {
		args = append(args, "--exclude=/"+strings.Trim(e, "/")+"/")
	}
	if store == "folder" {
		if prev != "" {
			args = append(args, "--link-dest=../"+prev)
		}
	} else {
		args = append(args, "--inplace") // only changed blocks, so snapshots share the rest
	}
	args = append(args, strings.TrimSuffix(src, "/")+"/", "root@"+c.Dest.Host+":snapmgr/"+store+"/"+name+"/"+snap)
	cmd := exec.Command("rsync", append([]string{"--info=progress2", "--no-inc-recursive"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := runWithProgress(cmd); err != nil {
		// rsync 24 = some files vanished during the copy; fine for a snapshot source.
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 24 {
			return nil
		}
		return fmt.Errorf("%s: rsync: %v: %s", c.Dest.Name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// Commit turns the copy just rsynced into the snapshot(s) snaps there.
func (c Client) Commit(store, name string, snaps ...string) error {
	return c.call(nil, append([]string{"commit", store, name}, snaps...)...)
}

// List returns whether name exists there and its snapshots.
func (c Client) List(kind, name string) (ListReply, error) {
	var r ListReply
	return r, c.call(&r, "list", kind, name)
}

// Destroy removes one autosnap there.
func (c Client) Destroy(kind, name, snap string) error {
	return c.call(nil, "destroy", kind, name, snap)
}

// Forget deletes one whole backup there (snapshots and copy).
func (c Client) Forget(store, name string) error {
	return c.call(nil, "forget", store, name)
}

// SendCmd is the ssh command whose output is a full zfs/btrfs stream of
// the buddy's copy of name@snap (for restores).
func (c Client) SendCmd(store, name, snap string) *exec.Cmd {
	return c.Cmd("send", store, name, snap)
}

// RsyncFrom copies the buddy's copy of name/snap into the folder dst.
func (c Client) RsyncFrom(store, name, snap, dst string) error {
	cmd := exec.Command("rsync", "--info=progress2", "--no-inc-recursive", "-aHAX", "--numeric-ids", "-e", c.sshCommand(),
		"root@"+c.Dest.Host+":snapmgr/"+store+"/"+name+"/"+snap+"/", strings.TrimSuffix(dst, "/")+"/")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := runWithProgress(cmd); err != nil {
		return fmt.Errorf("%s: rsync: %v: %s", c.Dest.Name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// RecvCmd is the ssh command that receives one snapshot stream (pipe a
// send into its stdin).
func (c Client) RecvCmd(kind, name, snap, base string) *exec.Cmd {
	args := []string{"recv", kind, name, snap}
	if base != "" {
		args = append(args, base)
	}
	return c.Cmd(args...)
}

// RsyncProgress, if set, is told how an rsync copy is going every
// RsyncProgressEvery, and once more when it ends (final = true).
var RsyncProgress func(final bool, bytes int64, percent, rate string)

var RsyncProgressEvery = 30 * time.Second

// runWithProgress runs an rsync started with --info=progress2 and passes
// its overall progress line on to RsyncProgress.
func runWithProgress(cmd *exec.Cmd) error {
	var mu sync.Mutex
	last := ""
	cmd.Stdout = lineFunc(func(l string) { mu.Lock(); last = l; mu.Unlock() })
	report := func(final bool) {
		mu.Lock()
		l := last
		mu.Unlock()
		// "  1,234,567  45%   12.34MB/s    0:01:23 (xfr#12, to-chk=100/2000)"
		f := strings.Fields(l)
		if RsyncProgress == nil || len(f) < 3 || !strings.HasSuffix(f[1], "%") {
			return
		}
		b, _ := strconv.ParseInt(strings.ReplaceAll(f[0], ",", ""), 10, 64)
		RsyncProgress(final, b, f[1], f[2])
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(RsyncProgressEvery)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			if err == nil {
				report(true)
			}
			return err
		case <-tick.C:
			report(false)
		}
	}
}

// lineFunc is a writer that calls f with each line (split on \r or \n).
type lineFunc func(string)

func (f lineFunc) Write(p []byte) (int, error) {
	for _, l := range strings.FieldsFunc(string(p), func(r rune) bool { return r == '\r' || r == '\n' }) {
		if strings.TrimSpace(l) != "" {
			f(l)
		}
	}
	return len(p), nil
}
