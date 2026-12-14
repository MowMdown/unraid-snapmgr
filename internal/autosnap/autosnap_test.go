package autosnap

import (
	"testing"
	"time"
)

func at(s string) time.Time {
	t, _ := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	return t
}

func TestParseSnap(t *testing.T) {
	for name, ok := range map[string]bool{
		"autosnap_2026-12-14_12:00:00_hourly": true, // zfs/sanoid
		"autosnap_2026-12-14_12-00-00_daily":  true, // btrfs
		"2026-12-14_12-00-00":                 false, // manual
		"autosnap_2026-12-14_12-00-00_bogus":  false,
	} {
		if _, got := parseSnap(name); got != ok {
			t.Errorf("parseSnap(%q) = %v, want %v", name, got, ok)
		}
	}
}

func TestDue(t *testing.T) {
	k := Keep{Hourly: 2, Daily: 1, Weekly: 1}
	snaps := parseSnaps([]string{
		"autosnap_2026-12-14_11-00-00_hourly",
		"autosnap_2026-12-14_00-00-00_daily",
		"autosnap_2026-12-14_00-00-00_weekly", // Monday 2026-12-14
	})
	got := due(k, snaps, at("2026-12-14 12:05"))
	if len(got) != 1 || got[0] != "hourly" {
		t.Fatalf("due = %v, want [hourly]", got)
	}
	got = due(k, snaps, at("2026-12-21 00:01")) // next Monday
	if len(got) != 3 {
		t.Fatalf("due next week = %v, want hourly, daily, weekly", got)
	}
}

func TestExpired(t *testing.T) {
	k := Keep{Hourly: 2}
	snaps := parseSnaps([]string{
		"autosnap_2026-12-14_09-00-00_hourly",
		"autosnap_2026-12-14_10-00-00_hourly",
		"autosnap_2026-12-14_11-00-00_hourly",
		"autosnap_2026-12-14_00-00-00_daily", // keep 0 -> expired
		"manual-thing",
	})
	got := expired(k, snaps, map[string]bool{"autosnap_2026-12-14_00-00-00_daily": true})
	if len(got) != 1 || got[0].Name != "autosnap_2026-12-14_09-00-00_hourly" {
		t.Fatalf("expired = %v", got)
	}
}

func TestValidate(t *testing.T) {
	bad := Config{Jobs: []Job{{Kind: "zfs", Dataset: "cache", Replicate: Replication{Enabled: true, Target: "b", Host: "-oProxyCommand=x"}}}}
	if bad.Validate() == nil {
		t.Error("host starting with - accepted")
	}
	good := Config{Jobs: []Job{{Kind: "zfs", Dataset: "cache", Replicate: Replication{Enabled: true, Target: "backup/cache", Host: "root@10.0.0.5"}}}}
	if err := good.Validate(); err != nil {
		t.Error(err)
	}
}
