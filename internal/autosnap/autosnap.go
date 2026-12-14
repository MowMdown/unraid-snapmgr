// Package autosnap takes, prunes and replicates scheduled snapshots of
// btrfs subvolumes and zfs datasets, sanoid/syncoid style. It runs from
// cron (`snapmgr autosnap`); jobs are edited on the plugin settings page.
//
// Only snapshots named autosnap_<time>_<period> are ever pruned, so
// manual snapshots are never touched.
package autosnap

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"snapmgr/internal/buddy"
)

// Default file locations on Unraid.
const (
	DefaultJobsFile = "/boot/config/plugins/snapmgr/jobs.json"
	DefaultLogFile  = "/var/log/snapmgr-autosnap.log"
)

// Keep is how many snapshots of each period to keep. 0 = don't take any.
type Keep struct {
	Frequent int `json:"frequent"` // every 15 minutes
	Hourly   int `json:"hourly"`
	Daily    int `json:"daily"`
	Weekly   int `json:"weekly"`
	Monthly  int `json:"monthly"`
	Yearly   int `json:"yearly"`
}

// DefaultKeep is what a new job starts with (jobs start disabled).
var DefaultKeep = Keep{Daily: 7, Weekly: 4, Monthly: 3}

// Replication sends a job's autosnaps to a local pool/disk or to a buddy.
type Replication struct {
	Enabled bool   `json:"enabled"`
	Dest    string `json:"dest"`   // "" = local, else a destination name from Settings
	Target  string `json:"target"` // local only: zfs dataset, or btrfs folder for received snapshots
	Prune   bool   `json:"prune"`  // apply the same keep counts on the target
}

// Job is one snapshot schedule for a subvolume or dataset.
type Job struct {
	Kind      string      `json:"kind"`    // "btrfs" or "zfs"
	Mount     string      `json:"mount"`   // btrfs: filesystem mountpoint
	Path      string      `json:"path"`    // btrfs: subvolume path from the top level
	Dataset   string      `json:"dataset"` // zfs
	Recursive bool        `json:"recursive"`
	Enabled   bool        `json:"enabled"`
	Keep      Keep        `json:"keep"`
	Replicate Replication `json:"replicate"`
}

// Name is a readable id for logs.
func (j Job) Name() string {
	if j.Kind == "zfs" {
		return "zfs:" + j.Dataset
	}
	return "btrfs:" + strings.TrimSuffix(j.Mount, "/") + "/" + j.Path
}

// Config is the jobs file.
type Config struct {
	Jobs []Job `json:"jobs"`
}

// Validate checks a config before it's saved.
func (c Config) Validate() error {
	seen := map[string]bool{}
	for _, j := range c.Jobs {
		switch j.Kind {
		case "zfs":
			if j.Dataset == "" {
				return fmt.Errorf("zfs job without a dataset")
			}
		case "btrfs":
			if j.Mount == "" || strings.Trim(j.Path, "/") == "" {
				return fmt.Errorf("btrfs job needs a mount and subvolume path")
			}
		default:
			return fmt.Errorf("unknown job kind %q", j.Kind)
		}
		if seen[j.Name()] {
			return fmt.Errorf("%s has two jobs", j.Name())
		}
		seen[j.Name()] = true
		k := j.Keep
		for _, n := range []int{k.Frequent, k.Hourly, k.Daily, k.Weekly, k.Monthly, k.Yearly} {
			if n < 0 || n > 10000 {
				return fmt.Errorf("%s: keep counts must be 0-10000", j.Name())
			}
		}
		r := j.Replicate
		if r.Enabled && r.Dest == "" {
			if r.Target == "" {
				return fmt.Errorf("%s: local replication needs a target", j.Name())
			}
			if j.Kind == "btrfs" && !strings.HasPrefix(r.Target, "/") {
				return fmt.Errorf("%s: btrfs target must be an absolute folder path", j.Name())
			}
			if j.Kind == "zfs" && (strings.HasPrefix(r.Target, "/") || strings.HasPrefix(r.Target, "-") || strings.Contains(r.Target, "@")) {
				return fmt.Errorf("%s: zfs target must be a dataset name like backup/appdata", j.Name())
			}
		}
	}
	return nil
}

// Save writes the jobs file atomically.
func Save(path string, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads the jobs file; a missing file means no jobs.
func Load(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

// ---- periods and names ----

type period struct {
	name  string
	keep  func(Keep) int
	start func(time.Time) time.Time // start of the period containing t
}

func day(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

var periods = []period{
	{"frequent", func(k Keep) int { return k.Frequent }, func(t time.Time) time.Time {
		return day(t).Add(t.Sub(day(t)).Truncate(15 * time.Minute))
	}},
	{"hourly", func(k Keep) int { return k.Hourly }, func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, t.Location())
	}},
	{"daily", func(k Keep) int { return k.Daily }, day},
	{"weekly", func(k Keep) int { return k.Weekly }, func(t time.Time) time.Time {
		return day(t).AddDate(0, 0, -((int(t.Weekday()) + 6) % 7)) // Monday
	}},
	{"monthly", func(k Keep) int { return k.Monthly }, func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
	}},
	{"yearly", func(k Keep) int { return k.Yearly }, func(t time.Time) time.Time {
		return time.Date(t.Year(), 1, 1, 0, 0, 0, 0, t.Location())
	}},
}

// Snap is one autosnap, by its short name (no dataset@ or folder).
type Snap struct {
	Name   string
	Time   time.Time
	Period string
}

var snapName = regexp.MustCompile(`^autosnap_(\d{4}-\d\d-\d\d_\d\d[-:]\d\d[-:]\d\d)_(frequent|hourly|daily|weekly|monthly|yearly)$`)

// parseSnap returns the autosnap for name, or false for any other name.
func parseSnap(name string) (Snap, bool) {
	m := snapName.FindStringSubmatch(name)
	if m == nil {
		return Snap{}, false
	}
	t, err := time.ParseInLocation("2006-01-02_15-04-05", strings.ReplaceAll(m[1], ":", "-"), time.Local)
	if err != nil {
		return Snap{}, false
	}
	return Snap{Name: name, Time: t, Period: m[2]}, true
}

// parseSnaps keeps the autosnaps among names, oldest first.
func parseSnaps(names []string) []Snap {
	var out []Snap
	for _, n := range names {
		if s, ok := parseSnap(n); ok {
			out = append(out, s)
		}
	}
	// Same time: the order they're taken in (frequent first), which is
	// also their creation order on zfs.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Time.Equal(out[j].Time) {
			return periodIndex(out[i].Period) < periodIndex(out[j].Period)
		}
		return out[i].Time.Before(out[j].Time)
	})
	return out
}

func periodIndex(name string) int {
	for i, p := range periods {
		if p.name == name {
			return i
		}
	}
	return len(periods)
}

// due returns the periods that need a new snapshot at now.
func due(k Keep, snaps []Snap, now time.Time) []string {
	var out []string
	for _, p := range periods {
		if p.keep(k) <= 0 {
			continue
		}
		start := p.start(now)
		have := false
		for _, s := range snaps {
			if s.Period == p.name && !s.Time.Before(start) {
				have = true
				break
			}
		}
		if !have {
			out = append(out, p.name)
		}
	}
	return out
}

// expired returns the snapshots beyond each period's keep count (oldest
// go first), never including names in protect.
func expired(k Keep, snaps []Snap, protect map[string]bool) []Snap {
	var out []Snap
	for _, p := range periods {
		var of []Snap
		for _, s := range snaps {
			if s.Period == p.name {
				of = append(of, s)
			}
		}
		// newest first
		sort.Slice(of, func(i, j int) bool { return of[i].Time.After(of[j].Time) })
		for i, s := range of {
			if i >= p.keep(k) && !protect[s.Name] {
				out = append(out, s)
			}
		}
	}
	return out
}

// ---- running ----

// store is where a job's snapshots live (source or replication target).
type store interface {
	stampFormat() string     // time format used in names
	list() ([]string, error) // short names of all snapshots
	take(name string) error
	destroy(name string) error
}

// Options for one run.
type Options struct {
	DryRun bool
	Now    time.Time
}

// Run processes every enabled job: take due snapshots, replicate, prune.
// Errors in one job are logged and don't stop the others.
func Run(cfg Config, s buddy.Settings, opt Options) error {
	enabled := 0
	for _, j := range cfg.Jobs {
		if j.Enabled {
			enabled++
		}
	}
	mode := ""
	if opt.DryRun {
		mode = " (dry run: nothing is changed)"
	}
	log.Printf("run start: %d of %d jobs enabled%s", enabled, len(cfg.Jobs), mode)
	failed := 0
	for _, j := range cfg.Jobs {
		if !j.Enabled {
			continue
		}
		if err := runJob(j, s, opt); err != nil {
			log.Printf("%s: ERROR %v", j.Name(), err)
			failed++
		}
	}
	log.Printf("run done in %s: %d ok, %d failed", time.Since(opt.Now).Round(time.Millisecond), enabled-failed, failed)
	if failed > 0 {
		return fmt.Errorf("%d job(s) failed", failed)
	}
	return nil
}

func runJob(j Job, s buddy.Settings, opt Options) error {
	progressLabel = j.Name()
	src, err := sourceStore(j, opt.DryRun)
	if err != nil {
		return err
	}
	names, err := src.list()
	if err != nil {
		return err
	}
	snaps := parseSnaps(names)

	stamp := opt.Now.Format(src.stampFormat())
	taken, pruned := 0, 0
	for _, p := range due(j.Keep, snaps, opt.Now) {
		name := "autosnap_" + stamp + "_" + p
		log.Printf("%s: take %s", j.Name(), name)
		if !opt.DryRun {
			if err := src.take(name); err != nil {
				return err
			}
		}
		taken++
		snaps = append(snaps, Snap{Name: name, Time: opt.Now, Period: p})
	}

	// The newest snapshot both sides have is the base for the next
	// incremental send; never prune it.
	protect := map[string]bool{}
	var replErr error
	if j.Replicate.Enabled {
		var base string
		base, replErr = replicate(j, s, opt)
		if base != "" {
			protect[base] = true
		}
		if replErr != nil {
			replErr = fmt.Errorf("replicate: %w", replErr)
		}
	}

	if !opt.DryRun {
		if names, err = src.list(); err != nil {
			return err
		}
		snaps = parseSnaps(names)
	}
	for _, s := range expired(j.Keep, snaps, protect) {
		log.Printf("%s: prune %s", j.Name(), s.Name)
		if !opt.DryRun {
			if err := src.destroy(s.Name); err != nil {
				log.Printf("%s: prune %s: %v", j.Name(), s.Name, err)
				continue
			}
		}
		pruned++
	}
	log.Printf("%s: ok, %d autosnaps kept, %d taken, %d pruned", j.Name(), len(snaps)-pruned, taken, pruned)
	return replErr
}

// Main is `snapmgr autosnap [--dry-run]`, run from cron. It logs to
// logFile and holds a lock so runs never overlap.
// Main runs `snapmgr autosnap [--dry-run] [--job NAME]`, or sends one
// snapshot by hand: `snapmgr autosnap --send SNAP --kind K (--mount M
// --path P | --dataset D) (--to BUDDY | --target T)`, or restores one
// from a buddy: `... --restore SNAP --kind K ... --from BUDDY [--name
// BACKUP]`.
func Main(args []string, jobsFile, settingsFile, logFile string) int {
	opt := Options{Now: time.Now()}
	flags := map[string]string{}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-n" || a == "--dry-run":
			opt.DryRun = true
		case strings.HasPrefix(a, "--") && i+1 < len(args):
			flags[a[2:]] = args[i+1]
			i++
		}
	}
	sw := &sectionWriter{w: os.Stderr}
	if logFile != "" && !opt.DryRun {
		if fi, err := os.Stat(logFile); err == nil && fi.Size() > 2<<20 {
			_ = os.Rename(logFile, logFile+".1")
		}
		if f, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			defer f.Close()
			sw = &sectionWriter{w: f}
		}
	}
	log.SetOutput(sw)
	defer sw.Flush() // runs before f.Close
	lock, err := os.OpenFile("/var/run/snapmgr-autosnap.lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err == nil {
		defer lock.Close()
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			log.Printf("another autosnap run is still going; skipping")
			return 0
		}
	}
	cfg, err := Load(jobsFile)
	if err != nil {
		log.Printf("load %s: %v", jobsFile, err)
		return 1
	}
	s, err := buddy.Load(settingsFile)
	if err != nil {
		log.Printf("load %s: %v", settingsFile, err)
		return 1
	}
	// Unraid rewrites authorized_keys when root's keys are edited in its
	// UI; put the buddy keys back if they went missing.
	if !opt.DryRun {
		if err := buddy.SyncAuthorizedKeys(s); err != nil {
			log.Printf("authorized_keys: %v", err)
		}
	}
	if snap := flags["restore"]; snap != "" {
		j := Job{Kind: flags["kind"], Mount: flags["mount"], Path: flags["path"], Dataset: flags["dataset"],
			Replicate: Replication{Dest: flags["from"]}}
		dest, err := Restore(j, snap, flags["name"], s, opt)
		if err != nil {
			log.Printf("%s: ERROR restoring %s: %v", j.Name(), snap, err)
			return 1
		}
		if !opt.DryRun {
			log.Printf("%s: restored %s to %s", j.Name(), snap, dest)
		}
		return 0
	}
	if snap := flags["send"]; snap != "" {
		j := Job{Kind: flags["kind"], Mount: flags["mount"], Path: flags["path"], Dataset: flags["dataset"],
			Replicate: Replication{Enabled: true, Dest: flags["to"], Target: flags["target"]}}
		if err := SendOne(j, snap, s, opt); err != nil {
			log.Printf("%s: ERROR sending %s: %v", j.Name(), snap, err)
			return 1
		}
		log.Printf("%s: sent %s", j.Name(), snap)
		return 0
	}
	if name := flags["job"]; name != "" {
		// Run now for one job: it runs even if switched off.
		var one []Job
		for _, j := range cfg.Jobs {
			if j.Name() == name {
				j.Enabled = true
				one = append(one, j)
			}
		}
		if len(one) == 0 {
			log.Printf("no job %s", name)
			return 1
		}
		cfg.Jobs = one
	}
	if err := Run(cfg, s, opt); err != nil {
		log.Print(err)
		return 1
	}
	return 0
}
