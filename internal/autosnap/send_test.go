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

func TestSendAllNewestGroup(t *testing.T) {
	j := Job{Kind: "btrfs", Mount: "/mnt/x", Path: "a"}
	send := func(snap, parent string) *exec.Cmd { return nil }
	src := parseSnaps(names("2026-12-14_14-42-12", "weekly", "frequent", "monthly", "daily", "hourly"))
	const ts = "autosnap_2026-12-14_14-42-12_"

	// btrfs, first send: all five, frequent in full, the rest chained.
	f := &fakeTarget{}
	if _, err := sendAll(j, src, f, Options{}, send, false); err != nil {
		t.Fatal(err)
	}
	want := ts + "frequent<-," + ts + "hourly<-" + ts + "frequent," + ts + "daily<-" + ts + "hourly," +
		ts + "weekly<-" + ts + "daily," + ts + "monthly<-" + ts + "weekly"
	if strings.Join(f.got, ",") != want {
		t.Errorf("btrfs first send:\n got %v\nwant %v", f.got, want)
	}

	// btrfs, only weekly there (as from an older version): the other four follow.
	f = &fakeTarget{have: []string{ts + "weekly"}}
	if _, err := sendAll(j, src, f, Options{}, send, false); err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 4 {
		t.Errorf("btrfs catch-up sent %v, want the other 4", f.got)
	}

	// zfs, first send: frequent in full, then -I to monthly (covers the rest).
	f = &fakeTarget{}
	if _, err := sendAll(Job{Kind: "zfs", Dataset: "p/a"}, src, f, Options{}, send, true); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.got, ",") != ts+"frequent<-,"+ts+"monthly<-"+ts+"frequent" {
		t.Errorf("zfs first send: %v", f.got)
	}
}
