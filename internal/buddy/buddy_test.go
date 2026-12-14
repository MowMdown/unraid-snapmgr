package buddy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq1yYbQ7v2lK8z3x0m5n4p6r8t0v2x4z6b8d0f2h4j6 snapmgr@tower"

func TestParseKey(t *testing.T) {
	if k, err := ParseKey(testKey); err != nil || strings.Contains(k, "tower") {
		t.Fatalf("ParseKey = %q, %v", k, err)
	}
	for _, bad := range []string{"", "hello", `command="sh" ` + testKey, "ssh-ed25519 short"} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestSyncAuthorizedKeys(t *testing.T) {
	AuthorizedKeysFile = filepath.Join(t.TempDir(), "authorized_keys")
	own := "ssh-ed25519 AAAAOWNKEY me@laptop\n"
	os.WriteFile(AuthorizedKeysFile, []byte(own), 0o600)

	s := Settings{Receive: Receive{Enabled: true, Buddies: []Buddy{
		{Name: "bob", Key: testKey, Enabled: true, Type: "zfs", Location: "tank/b/bob"},
		{Name: "off", Key: testKey, Enabled: false},
	}}}
	if err := SyncAuthorizedKeys(s); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(AuthorizedKeysFile)
	got := string(b)
	if !strings.HasPrefix(got, own) || !strings.Contains(got, `receive --buddy bob",restrict ssh-ed25519`) || strings.Contains(got, "buddy off") {
		t.Fatalf("unexpected file:\n%s", got)
	}
	// Sync again with receiving off: only the user's own key stays.
	s.Receive.Enabled = false
	if err := SyncAuthorizedKeys(s); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(AuthorizedKeysFile)
	if string(b) != own {
		t.Fatalf("after disable:\n%s", b)
	}
}

func TestServeRejects(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "settings.json")
	s := Settings{Receive: Receive{Enabled: true, Buddies: []Buddy{{Name: "bob", Key: testKey, Enabled: true, Type: "zfs", Location: "tank/b/bob"}}}}
	if err := Save(file, s); err != nil {
		t.Fatal(err)
	}
	for _, req := range []string{
		"snapmgr list zfs ../etc",
		"snapmgr recv zfs data notasnap",
		"snapmgr destroy zfs data manual-snap",
		"snapmgr list btrfs data", // btrfs not offered
		"rm -rf /",
	} {
		if err := serve(file, "bob", req, nil, &strings.Builder{}); err == nil {
			t.Errorf("accepted %q", req)
		}
	}
	if err := serve(file, "eve", "snapmgr info", nil, &strings.Builder{}); err == nil {
		t.Error("unknown buddy accepted")
	}
}

func TestRemoteName(t *testing.T) {
	for in, want := range map[string]string{
		"cache/appdata": "cache/appdata", "recon/test": "recon/test", "recon/@snapshots": "recon/snapshots",
		"../x": "x", "/a//b/": "a/b", "recon/autosnap_x": "recon/autosnap-x", "": "root", "cache/my dir": "cache/my_dir",
	} {
		got := RemoteName(in)
		if got != want {
			t.Errorf("RemoteName(%q) = %q, want %q", in, got, want)
		}
		if !ValidRemoteName(got) {
			t.Errorf("ValidRemoteName(%q) = false", got)
		}
	}
	for _, bad := range []string{"", "a/../b", "../a", "a//b", "/a", "a/", "a/.live", "a/autosnap_x", "a b"} {
		if ValidRemoteName(bad) {
			t.Errorf("ValidRemoteName(%q) = true", bad)
		}
	}
}

func TestChooseMode(t *testing.T) {
	cases := []struct {
		kind string
		info Info
		want string
	}{
		{"zfs", Info{Zfs: true, Btrfs: true}, "native zfs send"},
		{"btrfs", Info{Zfs: true, Btrfs: true}, "native btrfs send"},
		{"btrfs", Info{Zfs: true}, "rsync + zfs snapshots"},
		{"zfs", Info{Btrfs: true, Folder: true}, "rsync + btrfs snapshots"},
		{"zfs", Info{Folder: true}, "rsync + hardlink copies"},
	}
	for _, c := range cases {
		m, err := ChooseMode(c.kind, c.info)
		if err != nil || m.String() != c.want {
			t.Errorf("ChooseMode(%s, %+v) = %v, %v; want %s", c.kind, c.info, m, err, c.want)
		}
	}
	if _, err := ChooseMode("zfs", Info{}); err == nil {
		t.Error("no storage accepted")
	}
}

func TestServeRsyncRejects(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	s := Settings{Receive: Receive{Enabled: true, Buddies: []Buddy{{Name: "bob", Key: testKey, Enabled: true, Type: "rsync", Location: t.TempDir()}}}}
	if err := Save(file, s); err != nil {
		t.Fatal(err)
	}
	snap := "autosnap_2026-12-14_12-00-00_daily"
	for _, req := range []string{
		"rsync --server --sender -logDtpre.iLsfxC . snapmgr/folder/x/" + snap,        // send, not receive
		"rsync --server -logDtpre.iLsfxC . /etc",                                     // path we don't choose
		"rsync --server -logDtpre.iLsfxC . snapmgr/folder/../" + snap,                // escape
		"rsync --server --inplace -logDtpre.iLsfxC . snapmgr/folder/x/" + snap,       // inplace on hardlinks
		"rsync --server --rsync-path=sh -logDtpre.iLsfxC . snapmgr/folder/x/" + snap, // unknown option
		"rsync --server --link-dest=/etc -logDtpre.iLsfxC . snapmgr/folder/x/" + snap,
		"rsync --server -logDtpre.iLsfxC . snapmgr/zfs/x/" + snap, // zfs not offered
	} {
		if err := serve(file, "bob", req, nil, &strings.Builder{}); err == nil {
			t.Errorf("accepted %q", req)
		}
	}
}

func TestValidateLocations(t *testing.T) {
	b := func(name, loc string) Buddy {
		typ := "zfs"
		if strings.HasPrefix(loc, "/") {
			typ = "rsync"
		}
		return Buddy{Name: name, Key: testKey, Enabled: true, Type: typ, Location: loc}
	}
	for _, c := range []struct {
		buddies []Buddy
		ok      bool
	}{
		{[]Buddy{b("a", "tank/backups/a"), b("b", "/mnt/disk3/backups/b")}, true},
		{[]Buddy{b("a", "")}, false},                         // enabled, no location
		{[]Buddy{b("a", "tank")}, false},                     // whole pool
		{[]Buddy{b("a", "/mnt")}, false},                     // too shallow
		{[]Buddy{b("a", "/mnt/x/../y")}, false},              // not clean
		{[]Buddy{b("a", "tank/x"), b("b", "tank/x")}, false}, // shared
		{[]Buddy{{Name: "a", Key: testKey, Enabled: true, Type: "zfs", Location: "/mnt/disk3/a"}}, false}, // zfs wants a dataset
		{[]Buddy{{Name: "a", Key: testKey, Enabled: true, Type: "", Location: "tank/a"}}, false},          // no type
	} {
		err := Settings{Receive: Receive{Enabled: true, Buddies: c.buddies}}.Validate()
		if (err == nil) != c.ok {
			t.Errorf("%+v: err = %v", c.buddies, err)
		}
	}
}

func TestInventoryFolders(t *testing.T) {
	dir := t.TempDir()
	loc := filepath.Join(dir, "store", "bob")
	const a, b = "autosnap_2026-12-14_14-42-12_daily", "autosnap_2026-12-14_14-45-01_frequent"
	for _, p := range []string{
		"recon/test/" + a, "recon/test/" + b, "recon/test/.live/x",
		"recon/test/sub/" + a, "recon/test/" + b + ".incomplete", "cache/appdata/" + a, "empty/folder",
	} {
		if err := os.MkdirAll(filepath.Join(loc, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "settings.json")
	s := Settings{Receive: Receive{Enabled: true, Buddies: []Buddy{{Name: "bob", Key: testKey, Enabled: true, Type: "rsync", Location: loc}}}}
	if err := Save(file, s); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := serve(file, "bob", "snapmgr inventory", nil, &out); err != nil {
		t.Fatal(err)
	}
	var inv Inventory
	if err := json.Unmarshal([]byte(out.String()), &inv); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, it := range inv.Items {
		got[it.Name] = len(it.Snaps)
	}
	want := map[string]int{"recon/test": 2, "recon/test/sub": 1, "cache/appdata": 1}
	if inv.Store != "folder" || len(got) != len(want) {
		t.Fatalf("inventory = %+v", inv)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %d snaps, want %d (%+v)", k, got[k], v, inv)
		}
	}
}

func TestForgetFolder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses GNU rm --one-file-system")
	}
	base := t.TempDir()
	const a = "autosnap_2026-12-14_14-42-12_daily"
	for _, p := range []string{"recon/test/" + a + "/f", "recon/test/" + a + ".incomplete", "recon/test/sub/" + a, "recon/other/" + a} {
		if err := os.MkdirAll(filepath.Join(base, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sp := folderSpace{base: base}
	// The nested backup goes; its empty parent folder too, but not recon/test (still has data).
	if err := sp.forget("recon/test/sub"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "recon/test/sub")); !os.IsNotExist(err) {
		t.Error("recon/test/sub still there")
	}
	if err := sp.forget("recon/test"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "recon/test")); !os.IsNotExist(err) {
		t.Error("recon/test still there")
	}
	if _, err := os.Stat(filepath.Join(base, "recon/other", a)); err != nil {
		t.Error("recon/other was touched")
	}
	if err := sp.forget("never/was"); err != nil {
		t.Errorf("forget of a missing backup: %v", err)
	}
}

func TestServeRsyncSender(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "settings.json")
	s := Settings{Receive: Receive{Enabled: true, Buddies: []Buddy{{Name: "bob", Key: testKey, Enabled: true, Type: "rsync", Location: filepath.Join(dir, "b")}}}}
	if err := Save(file, s); err != nil {
		t.Fatal(err)
	}
	const snap = "autosnap_2026-12-14_14-42-12_daily"
	for _, req := range []string{
		"rsync --server --sender -logDtpre.iLsfxCIvu --remove-source-files . snapmgr/folder/recon/test/" + snap + "/",
		"rsync --server --sender -logDtpre.iLsfxCIvu . snapmgr/folder/../etc/" + snap + "/",
		"rsync --server --sender -logDtpre.iLsfxCIvu . snapmgr/folder/recon/test/notasnap/",
		"rsync --server --sender -logDtpre.iLsfxCIvu . snapmgr/folder/recon/test/" + snap + "/", // doesn't exist
	} {
		if err := serve(file, "bob", req, nil, &strings.Builder{}); err == nil {
			t.Errorf("accepted %q", req)
		}
	}
}
