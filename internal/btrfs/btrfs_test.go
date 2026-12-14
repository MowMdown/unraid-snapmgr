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
