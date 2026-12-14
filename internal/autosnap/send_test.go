package autosnap

import (
	"os/exec"
	"strings"
	"testing"
)

// fakeTarget records what was received.
type fakeTarget struct {
	have []string
	got  []string // "snap<-base"
}

func (f *fakeTarget) label() string                 { return "fake" }
func (f *fakeTarget) list() (bool, []string, error) { return len(f.have) > 0, f.have, nil }
func (f *fakeTarget) destroy(string) error          { return nil }
func (f *fakeTarget) receive(_ *exec.Cmd, snap, base string) error {
	f.got = append(f.got, snap+"<-"+base)
	f.have = append(f.have, snap)
	return nil
}

func names(stamp string, periods ...string) []string {
	var out []string
	for _, p := range periods {
		out = append(out, "autosnap_"+stamp+"_"+p)
	}
	return out
}

func TestSendAllEverything(t *testing.T) {
	j := Job{Kind: "btrfs", Mount: "/mnt/x", Path: "a"}
	send := func(snap, parent string) *exec.Cmd { return nil }
	const a = "autosnap_2026-12-14_14-42-12_"
	const b = "autosnap_2026-12-14_14-45-01_"
	src := parseSnaps(append(names("2026-12-14_14-42-12", "weekly", "frequent", "monthly", "daily", "hourly"),
		names("2026-12-14_14-45-01", "frequent")...))

	// btrfs, first send: all six, oldest in full, each from the one before.
	f := &fakeTarget{}
	base, err := sendAll(j, src, f, Options{}, send, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := a + "frequent<-," + a + "hourly<-" + a + "frequent," + a + "daily<-" + a + "hourly," +
		a + "weekly<-" + a + "daily," + a + "monthly<-" + a + "weekly," + b + "frequent<-" + a + "monthly"
	if strings.Join(f.got, ",") != want || base != b+"frequent" {
		t.Errorf("btrfs first send:\n got %v (base %s)\nwant %v", f.got, base, want)
	}

	// btrfs, buddy has only the newest (today's case): the five older
	// ones are filled in, the first from the newest.
	f = &fakeTarget{have: []string{b + "frequent"}}
	if _, err := sendAll(j, src, f, Options{}, send, false, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 5 || f.got[0] != a+"frequent<-"+b+"frequent" {
		t.Errorf("btrfs fill-in: %v", f.got)
	}

	// zfs, first send: oldest in full, then -I to the newest.
	f = &fakeTarget{}
	if _, err := sendAll(Job{Kind: "zfs", Dataset: "p/a"}, src, f, Options{}, send, true, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.got, ",") != a+"frequent<-,"+b+"frequent<-"+a+"frequent" {
		t.Errorf("zfs first send: %v", f.got)
	}
}

func TestClosest(t *testing.T) {
	names := []string{
		"autosnap_2026-12-14_14-42-12_daily", "autosnap_2026-12-14_14-45-01_frequent",
		"manual_2026-12-14_14-39-25", "something-else",
	}
	for snap, want := range map[string]string{
		"manual_2026-12-14_14-44-00":          "autosnap_2026-12-14_14-45-01_frequent",
		"manual_2026-12-14_14-40-00":          "manual_2026-12-14_14-39-25",
		"autosnap_2026-12-14_15-00-00_hourly": "autosnap_2026-12-14_14-45-01_frequent",
	} {
		if got := closest(snap, names); got != want {
			t.Errorf("closest(%s) = %s, want %s", snap, got, want)
		}
	}
	if closest("manual_x", nil) != "" {
		t.Error("closest of nothing")
	}
}

func TestZfsNewestCommonAnyName(t *testing.T) {
	src := []string{"autosnap_2026-12-14_14-42-12_daily", "manual_2026-12-14_14-50-00", "autosnap_2026-12-14_15-00-00_hourly"}
	dst := []string{"autosnap_2026-12-14_14-42-12_daily", "manual_2026-12-14_14-50-00"}
	if got := zfsNewestCommon(src, dst); got != "manual_2026-12-14_14-50-00" {
		t.Errorf("got %s", got)
	}
}

func TestRestoreName(t *testing.T) {
	for in, want := range map[string]string{
		"autosnap_2026-12-14_14-42-12_weekly": "restore_2026-12-14_14-42-12_weekly",
		"manual_2026-12-14_14-39-25":          "restore_2026-12-14_14-39-25",
	} {
		if got := RestoreName(in); got != want {
			t.Errorf("RestoreName(%s) = %s", in, got)
		}
	}
}
