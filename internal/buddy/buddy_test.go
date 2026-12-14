package buddy

import (
	"os"
	"path/filepath"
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

	s := Settings{Receive: Receive{Enabled: true, ZfsRoot: "tank/b", Buddies: []Buddy{
		{Name: "bob", Key: testKey, Enabled: true},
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
	s := Settings{Receive: Receive{Enabled: true, ZfsRoot: "tank/b", Buddies: []Buddy{{Name: "bob", Key: testKey, Enabled: true}}}}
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
	for in, want := range map[string]string{"cache/appdata": "cache_appdata", "recon/@snapshots": "recon__snapshots", "../x": "x"} {
		if got := RemoteName(in); got != want {
			t.Errorf("RemoteName(%q) = %q, want %q", in, got, want)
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
	s := Settings{Receive: Receive{Enabled: true, FolderRoot: t.TempDir(), Buddies: []Buddy{{Name: "bob", Key: testKey, Enabled: true}}}}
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
