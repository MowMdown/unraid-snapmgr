package buddy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// The receive side. sshd runs `snapmgr receive --buddy NAME` for a buddy's
// key; what the sender asked for is in SSH_ORIGINAL_COMMAND:
//
//	snapmgr info
//	snapmgr list    <store> <name>
//	snapmgr recv    <zfs|btrfs> <name> <snap> [<base>]   native stream on stdin
//	snapmgr commit  <store> <name> <snap> [<extra>...]    after an rsync
//	snapmgr destroy <store> <name> <snap>
//	rsync --server … . snapmgr/<store>/<name>/<snap>     file-level copy
//	snapmgr inventory                                    everything stored for you
//	snapmgr forget  <store> <name>                       delete one whole backup
//	snapmgr send    <store> <name> <snap>                send a copy back (restore)
//	rsync --server --sender … . snapmgr/<store>/<name>/<snap>/   restore by rsync
//
// <name> is a path like "recon/test" or "cache/appdata", see RemoteName.
//
// <store> is where it lands on this server: "zfs" (dataset), "btrfs"
// (folder on btrfs) or "folder" (any filesystem, hardlink copies). <name>
// is the sender's RemoteName for a source; everything for buddy B lives
// under B's own location/<name>. Only autosnap_ and manual_ snapshots can be made or removed.

// SnapNameRe is what can be sent to a buddy: scheduled autosnap_ ones
// and manual_ ones (sent by hand, never pruned by schedules). No dots, so
// a name can't end in .incomplete.
var SnapNameRe = regexp.MustCompile(`^(autosnap_\d{4}-\d\d-\d\d_\d\d[-:]\d\d[-:]\d\d_(frequent|hourly|daily|weekly|monthly|yearly)|manual_[A-Za-z0-9_:-]{1,100})$`)

const incomplete = ".incomplete"

// Protocol is the buddy protocol version. Both ends must match.
const Protocol = 1

// Info is the receiver's answer to `info`: which stores it offers.
type Info struct {
	Protocol   int    `json:"protocol"`
	Buddy      string `json:"buddy"`
	Zfs        bool   `json:"zfs"`
	Btrfs      bool   `json:"btrfs"`
	Folder     bool   `json:"folder"`
	QuotaBytes uint64 `json:"quotaBytes"` // 0 = no limit
	UsedBytes  uint64 `json:"usedBytes"`
}

// Inventory is the answer to `inventory`: every backup stored for the
// sender, with its snapshots.
type Inventory struct {
	Store      string          `json:"store"`
	QuotaBytes uint64          `json:"quotaBytes"`
	UsedBytes  uint64          `json:"usedBytes"`
	Items      []InventoryItem `json:"items"`
}

type InventoryItem struct {
	Name  string          `json:"name"` // e.g. recon/test
	Snaps []InventorySnap `json:"snaps"`
}

type InventorySnap struct {
	Name string `json:"name"`
	Used uint64 `json:"used,omitempty"` // zfs only
}

// ListReply is the answer to `list`.
type ListReply struct {
	Exists bool     `json:"exists"`
	Snaps  []string `json:"snaps"`
}

// Serve handles one SSH request for buddy name. It returns the exit code.
func Serve(settingsFile, name string, stdin io.Reader, stdout, stderr io.Writer) int {
	if err := serve(settingsFile, name, os.Getenv("SSH_ORIGINAL_COMMAND"), stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "snapmgr:", err)
		return 1
	}
	return 0
}

func serve(settingsFile, name, request string, stdin io.Reader, stdout io.Writer) error {
	s, err := Load(settingsFile)
	if err != nil {
		return err
	}
	b, ok := s.Buddy(name)
	if !s.Receive.Enabled || !ok || !b.Enabled {
		return errors.New("this server isn't accepting backups from you right now")
	}
	args := strings.Fields(request)
	if len(args) > 0 && args[0] == "rsync" {
		return serveRsync(s, b, args, stdin, stdout)
	}
	if len(args) > 0 && args[0] == "snapmgr" {
		args = args[1:]
	}
	if len(args) == 0 {
		return errors.New("no request")
	}
	verb, args := args[0], args[1:]

	if verb == "info" {
		info := Info{Protocol: Protocol, Buddy: name, QuotaBytes: uint64(b.QuotaGB) << 30}
		store, _, err := StoreOf(b)
		if err != nil {
			return err
		}
		switch store {
		case "zfs":
			info.Zfs = true
		case "btrfs":
			info.Btrfs = true
		default:
			info.Folder = true
		}
		info.UsedBytes, _ = Used(b)
		return json.NewEncoder(stdout).Encode(info)
	}

	if verb == "inventory" {
		inv, err := inventory(b)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(inv)
	}

	if len(args) < 2 {
		return errors.New("bad request")
	}
	sp, err := spaceFor(s, b, args[0])
	if err != nil {
		return err
	}
	rname := args[1]
	if !ValidRemoteName(rname) {
		return fmt.Errorf("bad name %q", rname)
	}
	snapArg := func(i int) (string, error) {
		if len(args) <= i || !SnapNameRe.MatchString(args[i]) {
			return "", errors.New("bad or missing snapshot name")
		}
		return args[i], nil
	}

	switch verb {
	case "list":
		exists, snaps, err := sp.list(rname)
		if err != nil {
			return err
		}
		if snaps == nil {
			snaps = []string{}
		}
		return json.NewEncoder(stdout).Encode(ListReply{Exists: exists, Snaps: snaps})
	case "recv":
		snap, err := snapArg(2)
		if err != nil {
			return err
		}
		base := ""
		if len(args) > 3 {
			if base, err = snapArg(3); err != nil {
				return err
			}
		}
		if err := checkQuota(s, b); err != nil {
			return err
		}
		n, ok := sp.(nativeSpace)
		if !ok {
			return errors.New("this store only takes rsync copies")
		}
		return n.recv(rname, snap, base, stdin)
	case "commit":
		var snaps []string
		for i := 2; i < len(args); i++ {
			snap, err := snapArg(i)
			if err != nil {
				return err
			}
			snaps = append(snaps, snap)
		}
		if len(snaps) == 0 {
			return errors.New("bad or missing snapshot name")
		}
		return sp.commit(rname, snaps)
	case "destroy":
		snap, err := snapArg(2)
		if err != nil {
			return err
		}
		return sp.destroy(rname, snap)
	case "forget":
		return sp.forget(rname)
	case "send":
		snap, err := snapArg(2)
		if err != nil {
			return err
		}
		ns, ok := sp.(nativeSpace)
		if !ok {
			return errors.New("this store keeps rsync copies; restore them with rsync")
		}
		return ns.send(rname, snap, stdout)
	}
	return fmt.Errorf("unknown request %q", verb)
}

func checkQuota(s Settings, b Buddy) error {
	if b.QuotaGB <= 0 {
		return nil
	}
	if u, err := Used(b); err == nil && u >= uint64(b.QuotaGB)<<30 {
		return fmt.Errorf("your quota of %d GB on this server is full", b.QuotaGB)
	}
	return nil
}

// StoreOf returns how buddy b's backups are kept here ("zfs", "btrfs" or
// "folder" for rsync) and the dataset or folder to use. A btrfs location
// must really be on btrfs.
func StoreOf(b Buddy) (store, base string, err error) {
	loc := strings.TrimRight(strings.TrimSpace(b.Location), "/")
	if loc == "" {
		return "", "", errors.New("no storage location set for you on this server")
	}
	switch b.Type {
	case "zfs":
		return "zfs", loc, nil
	case "rsync":
		return "folder", loc, nil
	case "btrfs":
		// The folder may not exist yet: check the nearest existing parent.
		p := loc
		for {
			if _, err := os.Stat(p); err == nil || filepath.Dir(p) == p {
				break
			}
			p = filepath.Dir(p)
		}
		var st syscall.Statfs_t
		if err := syscall.Statfs(p, &st); err != nil {
			return "", "", err
		}
		if uint32(st.Type) != 0x9123683E {
			return "", "", fmt.Errorf("%s is set as btrfs but isn't on a btrfs filesystem", loc)
		}
		return "btrfs", loc, nil
	}
	return "", "", fmt.Errorf("unknown storage type %q", b.Type)
}

func spaceFor(s Settings, b Buddy, store string) (space, error) {
	have, base, err := StoreOf(b)
	if err != nil {
		return nil, err
	}
	if have != store {
		return nil, fmt.Errorf("this server keeps your backups as %s, not %s", have, store)
	}
	switch store {
	case "zfs":
		return zfsSpace{base: base, quotaGB: b.QuotaGB}, nil
	case "btrfs":
		return btrfsSpace{base: base}, nil
	}
	return folderSpace{base: base}, nil
}

// ---- rsync ----

// rsync options the server side may get. Anything else is refused.
var rsyncShortRe = regexp.MustCompile(`^-[A-Za-z.]+$`)
var rsyncLongOK = map[string]bool{
	"--delete": true, "--delete-during": true, "--delete-delay": true, "--numeric-ids": true,
	"--partial": true, "--inplace": true, "--no-whole-file": true,
	"--no-inc-recursive": true, "--no-i-r": true,
}
var linkDestRe = regexp.MustCompile(`^--link-dest=\.\./((?:autosnap|manual)_[0-9A-Za-z_:-]+)$`)

// serveRsync runs `rsync --server` into the buddy's area after checking
// it's a plain receive with known options, into a path we choose.
func serveRsync(s Settings, b Buddy, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) < 4 || args[1] != "--server" || args[len(args)-2] != "." {
		return errors.New("only rsync receives are allowed")
	}
	for _, o := range args[2 : len(args)-2] {
		if o == "--sender" {
			return serveRsyncSend(s, b, args, stdin, stdout)
		}
	}
	// Last arg: snapmgr/<store>/<name>/<snap>
	p := strings.Split(args[len(args)-1], "/")
	if len(p) < 4 || p[0] != "snapmgr" || !SnapNameRe.MatchString(p[len(p)-1]) {
		return errors.New("bad rsync destination")
	}
	rname := strings.Join(p[2:len(p)-1], "/")
	if !ValidRemoteName(rname) {
		return errors.New("bad rsync destination")
	}
	sp, err := spaceFor(s, b, p[1])
	if err != nil {
		return err
	}
	opts := args[2 : len(args)-2]
	hardlinks := p[1] == "folder"
	for _, o := range opts {
		switch {
		case o == "--sender":
			return errors.New("only rsync receives are allowed")
		case rsyncShortRe.MatchString(o), rsyncLongOK[o]:
		case linkDestRe.MatchString(o) && hardlinks:
			if !SnapNameRe.MatchString(linkDestRe.FindStringSubmatch(o)[1]) {
				return errors.New("bad --link-dest")
			}
		default:
			return fmt.Errorf("rsync option %q not allowed", o)
		}
		if hardlinks && o == "--inplace" {
			return errors.New("--inplace would change files shared with older copies")
		}
	}
	if err := checkQuota(s, b); err != nil {
		return err
	}
	dest, err := sp.rsyncDest(rname, p[len(p)-1])
	if err != nil {
		return err
	}
	cmd := exec.Command("rsync", append(append([]string{"--server"}, opts...), ".", dest)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, os.Stderr
	return cmd.Run()
}

// serveRsyncSend sends one stored snapshot's files back (a restore):
// `rsync --server --sender <opts> . snapmgr/<store>/<name>/<snap>/`.
// Read-only: only plain copy options are allowed.
func serveRsyncSend(s Settings, b Buddy, args []string, stdin io.Reader, stdout io.Writer) error {
	p := strings.Split(strings.TrimSuffix(args[len(args)-1], "/"), "/")
	if len(p) < 4 || p[0] != "snapmgr" || !SnapNameRe.MatchString(p[len(p)-1]) {
		return errors.New("bad rsync source")
	}
	rname := strings.Join(p[2:len(p)-1], "/")
	if !ValidRemoteName(rname) {
		return errors.New("bad rsync source")
	}
	opts := args[2 : len(args)-2]
	for _, o := range opts {
		if o != "--sender" && !rsyncShortRe.MatchString(o) && o != "--numeric-ids" && o != "--no-inc-recursive" && o != "--no-i-r" {
			return fmt.Errorf("rsync option %q not allowed", o)
		}
	}
	sp, err := spaceFor(s, b, p[1])
	if err != nil {
		return err
	}
	src, err := sp.snapPath(rname, p[len(p)-1])
	if err != nil {
		return err
	}
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("no snapshot %s of %s here", p[len(p)-1], rname)
	}
	cmd := exec.Command("rsync", append(append([]string{"--server"}, opts...), ".", src+"/")...)
	// The sender reads the receiver's file requests on stdin.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, os.Stderr
	return cmd.Run()
}

// ---- storage spaces ----

// space is one buddy's area in one store.
type space interface {
	list(name string) (bool, []string, error)
	rsyncDest(name, snap string) (string, error) // where an rsync copy goes
	commit(name string, snaps []string) error    // turn the rsync copy into snapshots
	destroy(name, snap string) error
	forget(name string) error // remove the whole backup (not nested ones)
	// snapPath is the folder holding snapshot snap's files (for restores).
	snapPath(name, snap string) (string, error)
}

// nativeSpace also takes zfs/btrfs send streams.
type nativeSpace interface {
	space
	recv(name, snap, base string, stream io.Reader) error
	send(name, snap string, out io.Writer) error // a full stream back, for restores
}

// Used is how much buddy b stores here.
func Used(b Buddy) (uint64, error) {
	store, base, err := StoreOf(b)
	if err != nil {
		return 0, err
	}
	switch store {
	case "zfs":
		out, err := run(nil, "zfs", "get", "-Hp", "-o", "value", "used", base)
		if err != nil {
			return 0, nil // not created yet
		}
		return strconv.ParseUint(strings.TrimSpace(out), 10, 64)
	case "btrfs":
		if _, err := os.Stat(base); err != nil {
			return 0, nil
		}
		// Exclusive + set-shared = real space used by the whole set.
		out, err := run(nil, "btrfs", "filesystem", "du", "-s", "--raw", base)
		if err != nil {
			return 0, err
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		f := strings.Fields(lines[len(lines)-1])
		if len(f) < 3 {
			return 0, nil
		}
		excl, _ := strconv.ParseUint(f[1], 10, 64)
		shared, _ := strconv.ParseUint(f[2], 10, 64)
		return excl + shared, nil
	}
	if _, err := os.Stat(base); err != nil {
		return 0, nil
	}
	// One du run counts each hardlinked file once.
	out, err := run(nil, "du", "-sb", base)
	if err != nil {
		return 0, err
	}
	if f := strings.Fields(out); len(f) > 0 {
		return strconv.ParseUint(f[0], 10, 64)
	}
	return 0, nil
}

// zfs: native receives into <base>/<name> (never mounted, read-only);
// rsync copies into a mounted <base>/<name>, then `zfs snapshot`.
type zfsSpace struct {
	base    string // the buddy's dataset
	quotaGB int
}

func (z zfsSpace) ensure() error {
	if _, err := run(nil, "zfs", "list", "-H", "-o", "name", z.base); err != nil {
		if _, err := run(nil, "zfs", "create", "-p", "-o", "canmount=off", z.base); err != nil {
			return err
		}
	}
	return ApplyZfsQuota(z.base, z.quotaGB)
}

// ApplyZfsQuota sets a buddy dataset's quota (0 = none).
func ApplyZfsQuota(dataset string, gb int) error {
	q := "none"
	if gb > 0 {
		q = strconv.Itoa(gb) + "G"
	}
	_, err := run(nil, "zfs", "set", "quota="+q, dataset)
	return err
}

func (z zfsSpace) list(name string) (bool, []string, error) {
	out, err := run(nil, "zfs", "list", "-H", "-o", "name", "-t", "snapshot", "-d", "1", z.base+"/"+name)
	if err != nil {
		if strings.Contains(err.Error(), "does not exist") {
			return false, nil, nil
		}
		return false, nil, err
	}
	var snaps []string
	for _, l := range strings.Fields(out) {
		if i := strings.IndexByte(l, '@'); i >= 0 {
			snaps = append(snaps, l[i+1:])
		}
	}
	return true, snaps, nil
}

func (z zfsSpace) recv(name, snap, base string, stream io.Reader) error {
	if err := z.ensure(); err != nil {
		return err
	}
	args := []string{"receive", "-u", "-o", "canmount=off", "-o", "readonly=on"}
	if base != "" {
		args = append(args, "-F")
	}
	if err := z.ensureParent(name); err != nil {
		return err
	}
	_, err := run(stream, "zfs", append(args, z.base+"/"+name)...)
	return err
}

// ensureParent creates the datasets above name (e.g. base/recon for
// recon/test) as unmounted containers.
func (z zfsSpace) ensureParent(name string) error {
	i := strings.LastIndexByte(name, '/')
	if i < 0 {
		return nil
	}
	parent := z.base + "/" + name[:i]
	if _, err := run(nil, "zfs", "list", "-H", "-o", "name", parent); err == nil {
		return nil
	}
	_, err := run(nil, "zfs", "create", "-p", "-o", "canmount=off", parent)
	return err
}

func (z zfsSpace) rsyncDest(name, snap string) (string, error) {
	if err := z.ensure(); err != nil {
		return "", err
	}
	ds := z.base + "/" + name
	if _, err := run(nil, "zfs", "list", "-H", "-o", "name", ds); err != nil {
		if err := z.ensureParent(name); err != nil {
			return "", err
		}
		if _, err := run(nil, "zfs", "create", ds); err != nil {
			return "", err
		}
	}
	out, err := run(nil, "zfs", "get", "-H", "-o", "value", "mountpoint,mounted", ds)
	if err != nil {
		return "", err
	}
	v := strings.Fields(out)
	if len(v) != 2 || !strings.HasPrefix(v[0], "/") {
		return "", fmt.Errorf("%s has no usable mountpoint", ds)
	}
	if v[1] != "yes" {
		if _, err := run(nil, "zfs", "mount", ds); err != nil {
			return "", err
		}
	}
	return v[0] + "/", nil
}

func (z zfsSpace) commit(name string, snaps []string) error {
	for _, snap := range snaps {
		if _, err := run(nil, "zfs", "snapshot", z.base+"/"+name+"@"+snap); err != nil {
			return err
		}
	}
	return nil
}

func (z zfsSpace) destroy(name, snap string) error {
	_, err := run(nil, "zfs", "destroy", z.base+"/"+name+"@"+snap)
	return err
}

// btrfs: snapshots in <base>/<name>/<snap>. Native receives land there
// directly; rsync copies go into the <base>/<name>/live subvolume, which
// is then snapshotted read-only.
type btrfsSpace struct {
	base string // the buddy's folder
}

// A dot name can't clash with a source name (those start with a letter
// or digit) or a snapshot.
const liveDir = ".live"

func (b btrfsSpace) list(name string) (bool, []string, error) {
	snaps, err := listDirs(filepath.Join(b.base, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil, nil
	}
	return true, snaps, err
}

func (b btrfsSpace) recv(name, snap, base string, stream io.Reader) error {
	dir := filepath.Join(b.base, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if _, err := run(stream, "btrfs", "receive", dir); err != nil {
		if _, statErr := os.Stat(filepath.Join(dir, snap)); statErr == nil {
			_, _ = run(nil, "btrfs", "subvolume", "delete", filepath.Join(dir, snap)) // no half snapshots
		}
		return err
	}
	return nil
}

func (b btrfsSpace) rsyncDest(name, snap string) (string, error) {
	dir := filepath.Join(b.base, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	live := filepath.Join(dir, liveDir)
	if _, err := os.Stat(live); errors.Is(err, os.ErrNotExist) {
		if _, err := run(nil, "btrfs", "subvolume", "create", live); err != nil {
			return "", err
		}
	}
	return live + "/", nil
}

func (b btrfsSpace) commit(name string, snaps []string) error {
	dir := filepath.Join(b.base, name)
	for _, snap := range snaps {
		if _, err := run(nil, "btrfs", "subvolume", "snapshot", "-r", filepath.Join(dir, liveDir), filepath.Join(dir, snap)); err != nil {
			return err
		}
	}
	return nil
}

func (b btrfsSpace) destroy(name, snap string) error {
	_, err := run(nil, "btrfs", "subvolume", "delete", filepath.Join(b.base, name, snap))
	return err
}

// folder: any filesystem. Each snapshot is a full folder tree; unchanged
// files are hardlinks to the previous one (rsync --link-dest). A copy is
// written to <snap>.incomplete and renamed when done.
type folderSpace struct {
	base string // the buddy's folder
}

func (f folderSpace) list(name string) (bool, []string, error) {
	snaps, err := listDirs(filepath.Join(f.base, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil, nil
	}
	return true, snaps, err
}

func (f folderSpace) rsyncDest(name, snap string) (string, error) {
	dir := filepath.Join(f.base, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Drop leftovers of other interrupted copies; resume this one.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), incomplete) && e.Name() != snap+incomplete {
			_, _ = run(nil, "rm", "-rf", "--one-file-system", filepath.Join(dir, e.Name()))
		}
	}
	return filepath.Join(dir, snap+incomplete) + "/", nil
}

func (f folderSpace) commit(name string, snaps []string) error {
	dir := filepath.Join(f.base, name)
	first := filepath.Join(dir, snaps[0])
	if err := os.Rename(first+incomplete, first); err != nil {
		return err
	}
	// More names for the same moment (e.g. _daily and _weekly): hardlink copies.
	for _, snap := range snaps[1:] {
		if _, err := run(nil, "cp", "-al", first, filepath.Join(dir, snap)); err != nil {
			return err
		}
	}
	return nil
}

func (f folderSpace) destroy(name, snap string) error {
	_, err := run(nil, "rm", "-rf", "--one-file-system", filepath.Join(f.base, name, snap))
	return err
}

// listDirs lists finished snapshot names in dir (not live, not .incomplete).
func listDirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		// Only snapshots: nested sources (recon/test/sub) live here too.
		if e.IsDir() && SnapNameRe.MatchString(n) {
			out = append(out, n)
		}
	}
	return out, nil
}

func run(stdin io.Reader, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Stdin = stdin
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

// inventory lists what's stored for buddy b: on zfs every dataset with
// autosnap_ snapshots, elsewhere every folder holding autosnap_ folders.
func inventory(b Buddy) (Inventory, error) {
	store, base, err := StoreOf(b)
	if err != nil {
		return Inventory{}, err
	}
	inv := Inventory{Store: store, QuotaBytes: uint64(b.QuotaGB) << 30, Items: []InventoryItem{}}
	inv.UsedBytes, _ = Used(b)
	index := map[string]int{}
	add := func(name string, sn InventorySnap) {
		i, ok := index[name]
		if !ok {
			i = len(inv.Items)
			index[name] = i
			inv.Items = append(inv.Items, InventoryItem{Name: name})
		}
		inv.Items[i].Snaps = append(inv.Items[i].Snaps, sn)
	}
	if store == "zfs" {
		out, err := run(nil, "zfs", "list", "-H", "-p", "-o", "name,used", "-t", "snapshot", "-r", base)
		if err != nil {
			if strings.Contains(err.Error(), "does not exist") {
				return inv, nil
			}
			return inv, err
		}
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			f := strings.Split(l, "\t")
			if len(f) != 2 {
				continue
			}
			ds, snap, ok := strings.Cut(f[0], "@")
			if !ok || !strings.HasPrefix(ds, base+"/") || !SnapNameRe.MatchString(snap) {
				continue
			}
			used, _ := strconv.ParseUint(f[1], 10, 64)
			add(strings.TrimPrefix(ds, base+"/"), InventorySnap{Name: snap, Used: used})
		}
	} else {
		var walk func(dir, rel string, depth int)
		walk = func(dir, rel string, depth int) {
			entries, err := os.ReadDir(dir)
			if err != nil || depth > 16 {
				return
			}
			for _, e := range entries {
				n := e.Name()
				if !e.IsDir() {
					continue
				}
				switch {
				case SnapNameRe.MatchString(n):
					if rel != "" {
						add(rel, InventorySnap{Name: n})
					}
				case strings.HasPrefix(n, ".") || strings.HasSuffix(n, incomplete):
				default:
					walk(filepath.Join(dir, n), strings.TrimPrefix(rel+"/"+n, "/"), depth+1)
				}
			}
		}
		walk(base, "", 0)
	}
	return inv, nil
}

// ---- forget: remove one whole backup ----

func (z zfsSpace) forget(name string) error {
	ds := z.base + "/" + name
	out, err := run(nil, "zfs", "list", "-H", "-o", "name", "-d", "1", "-t", "filesystem,volume", ds)
	if err != nil {
		if strings.Contains(err.Error(), "does not exist") {
			return nil
		}
		return err
	}
	if kids := strings.Fields(out); len(kids) > 1 {
		return fmt.Errorf("%s has backups inside it (%s); forget those first", name, strings.TrimPrefix(kids[1], z.base+"/"))
	}
	if _, err := run(nil, "zfs", "destroy", "-r", ds); err != nil {
		return err
	}
	// Remove the empty containers above it that we made (canmount=off,
	// no snapshots, no other children; destroy without -r refuses those).
	for n := name; strings.Contains(n, "/"); {
		n = n[:strings.LastIndexByte(n, '/')]
		parent := z.base + "/" + n
		cm, err := run(nil, "zfs", "get", "-H", "-o", "value", "canmount", parent)
		if err != nil || strings.TrimSpace(cm) != "off" {
			break
		}
		if _, err := run(nil, "zfs", "destroy", parent); err != nil {
			break
		}
	}
	return nil
}

func (b btrfsSpace) forget(name string) error {
	dir := filepath.Join(b.base, name)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, e := range entries {
		n := e.Name()
		p := filepath.Join(dir, n)
		switch {
		case SnapNameRe.MatchString(n), n == liveDir:
			if _, err := run(nil, "btrfs", "subvolume", "delete", p); err != nil {
				return err
			}
		case strings.HasSuffix(n, incomplete):
			if _, err := run(nil, "rm", "-rf", "--one-file-system", p); err != nil {
				return err
			}
		}
	}
	removeEmptyUp(b.base, dir)
	return nil
}

func (f folderSpace) forget(name string) error {
	dir := filepath.Join(f.base, name)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, e := range entries {
		n := e.Name()
		if SnapNameRe.MatchString(n) || strings.HasSuffix(n, incomplete) {
			if _, err := run(nil, "rm", "-rf", "--one-file-system", filepath.Join(dir, n)); err != nil {
				return err
			}
		}
	}
	removeEmptyUp(f.base, dir)
	return nil
}

// removeEmptyUp removes dir and then its parents while they're empty,
// stopping at base (kept).
func removeEmptyUp(base, dir string) {
	for dir != base && strings.HasPrefix(dir, base+"/") {
		if os.Remove(dir) != nil { // fails unless empty
			return
		}
		dir = filepath.Dir(dir)
	}
}

// ---- restores: send a stored snapshot back ----

func (z zfsSpace) send(name, snap string, out io.Writer) error {
	// -w: raw, so encrypted backups go back still encrypted (and plain
	// ones as they are).
	cmd := exec.Command("zfs", "send", "-w", z.base+"/"+name+"@"+snap)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("zfs send: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (z zfsSpace) snapPath(name, snap string) (string, error) {
	out, err := run(nil, "zfs", "get", "-H", "-o", "value", "mountpoint,mounted", z.base+"/"+name)
	if err != nil {
		return "", err
	}
	v := strings.Fields(out)
	if len(v) != 2 || v[1] != "yes" || !strings.HasPrefix(v[0], "/") {
		return "", fmt.Errorf("%s isn't mounted here, so it can't be read file by file", name)
	}
	return filepath.Join(v[0], ".zfs", "snapshot", snap), nil
}

func (b btrfsSpace) send(name, snap string, out io.Writer) error {
	cmd := exec.Command("btrfs", "send", "-q", filepath.Join(b.base, name, snap))
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("btrfs send: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (b btrfsSpace) snapPath(name, snap string) (string, error) {
	return filepath.Join(b.base, name, snap), nil
}

func (f folderSpace) snapPath(name, snap string) (string, error) {
	return filepath.Join(f.base, name, snap), nil
}
