package btrfs

import (
	"testing"

	"snapmgr/internal/diskutil"
)

func TestVisiblePath(t *testing.T) {
	top := []diskutil.MountPoint{{Mountpoint: "/mnt/cache", Options: "rw,subvolid=5,subvol=/"}}
	sub := []diskutil.MountPoint{{Mountpoint: "/mnt/cache", Options: "rw,subvolid=256,subvol=/appdata"}}
	cases := []struct {
		mounts []diskutil.MountPoint
		path   string
		want   string
	}{
		{top, "appdata/plex", "/mnt/cache/appdata/plex"},
		{sub, "appdata", "/mnt/cache"},
		{sub, "appdata/plex", "/mnt/cache/plex"},
		{sub, "system", ""},
	}
	for _, c := range cases {
		if got := visiblePath(c.path, c.mounts); got != c.want {
			t.Errorf("visiblePath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestParseSubvolumeLine(t *testing.T) {
	for _, line := range []string{
		// btrfs-progs 7.x
		"ID 260 gen 30957 parent 259 top level 259 parent_uuid 0fe642b1-aa2f-fe47-88f6-e0de00dda114 uuid 2e4e808a-2d76-3046-a547-471237da84f8 path .snapshots/test/2026-12-14_12-42-35",
		// older
		"ID 260 gen 30957 parent 259 top level 259 puuid 0fe642b1-aa2f-fe47-88f6-e0de00dda114 uuid 2e4e808a-2d76-3046-a547-471237da84f8 path .snapshots/test/2026-12-14_12-42-35",
	} {
		sv, err := parseSubvolumeLine(line)
		if err != nil || sv.ParentUUID != "0fe642b1-aa2f-fe47-88f6-e0de00dda114" || sv.Path != ".snapshots/test/2026-12-14_12-42-35" || sv.ID != 260 {
			t.Errorf("parse %q = %+v, %v", line, sv, err)
		}
	}
}

func TestParseReceived(t *testing.T) {
	line := "ID 278 gen 9 parent 266 top level 266 parent_uuid -                                    received_uuid 1d6d6f6a-0000-4000-8000-000000000001 uuid 2e4e808a-2d76-3046-a547-471237da84f9 path plexRAID/recon/test/autosnap_2026-12-14_14-42-12_hourly"
	sv, err := parseSubvolumeLine(line)
	if err != nil || !sv.Received || sv.IsSnapshot || sv.Path != "plexRAID/recon/test/autosnap_2026-12-14_14-42-12_hourly" {
		t.Errorf("parse = %+v, %v", sv, err)
	}
}
