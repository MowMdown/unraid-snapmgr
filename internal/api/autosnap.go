package api

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"snapmgr/internal/autosnap"
	"snapmgr/internal/btrfs"
	"snapmgr/internal/buddy"
	"snapmgr/internal/zfs"
)

// Snapshot jobs (autosnap): edited here, run by cron via `snapmgr autosnap`.

// JobsFile is the jobs file (SNAPMGR_JOBS overrides, for testing).
func JobsFile() string {
	if p := os.Getenv("SNAPMGR_JOBS"); p != "" {
		return p
	}
	return autosnap.DefaultJobsFile
}

// SettingsFile is the settings file (SNAPMGR_SETTINGS overrides).
func SettingsFile() string {
	if p := os.Getenv("SNAPMGR_SETTINGS"); p != "" {
		return p
	}
	return buddy.DefaultSettingsFile
}

func handleAutosnapGetJobs(w http.ResponseWriter, r *http.Request) {
	cfg, err := autosnap.Load(JobsFile())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if cfg.Jobs == nil {
		cfg.Jobs = []autosnap.Job{}
	}
	settings, _ := buddy.Load(SettingsFile())
	dests := settings.Destinations
	if dests == nil {
		dests = []buddy.Destination{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": cfg.Jobs, "defaultKeep": autosnap.DefaultKeep, "destinations": dests})
}

func handleAutosnapSaveJobs(w http.ResponseWriter, r *http.Request) {
	var cfg autosnap.Config
	if err := readJSON(r, &cfg); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	settings, err := buddy.Load(SettingsFile())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	for _, j := range cfg.Jobs {
		if d := j.Replicate.Dest; j.Replicate.Enabled && d != "" {
			if _, ok := settings.Destination(d); !ok {
				writeError(w, http.StatusBadRequest, errors.New(j.Name()+": destination "+d+" isn't set up in Settings"))
				return
			}
		}
	}
	if err := autosnap.Save(JobsFile(), cfg); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

// target is something a job can be set up for.
type target struct {
	Kind    string `json:"kind"`
	Mount   string `json:"mount,omitempty"`
	Path    string `json:"path,omitempty"`
	Dataset string `json:"dataset,omitempty"`
	Label   string `json:"label"`
}

// dockerID matches the 64-hex layer names Docker's btrfs/zfs drivers use.
var dockerID = regexp.MustCompile(`^[0-9a-f]{64}(-init)?$`)

// handleAutosnapTargets lists what can get a schedule: the user's own
// subvolumes and datasets. Left out: snapshots (taken or received),
// .snapshots, buddies' backups stored here, and Docker's layers.
func handleAutosnapTargets(w http.ResponseWriter, r *http.Request) {
	out, errs := listTargets()
	writeJSON(w, http.StatusOK, map[string]any{"targets": out, "errors": errs})
}

func listTargets() ([]target, []string) {
	out := []target{}
	var errs []string
	var buddyDirs, buddyDatasets []string
	if s, err := buddy.Load(SettingsFile()); err == nil {
		for _, b := range s.Receive.Buddies {
			if loc := strings.TrimRight(b.Location, "/"); strings.HasPrefix(loc, "/") {
				buddyDirs = append(buddyDirs, loc)
			} else if loc != "" {
				buddyDatasets = append(buddyDatasets, loc)
			}
		}
	}
	under := func(p string, roots []string) bool {
		for _, r := range roots {
			if p == r || strings.HasPrefix(p, r+"/") {
				return true
			}
		}
		return false
	}
	if fss, err := btrfs.ListFilesystems(); err == nil {
		for _, fs := range fss {
			// Skip Unraid's loop images (docker.img, libvirt.img): their
			// subvolumes belong to Docker/libvirt, not the user.
			if strings.HasPrefix(fs.Device, "/dev/loop") {
				continue
			}
			subs, err := btrfs.ListSubvolumes(fs.Mountpoint)
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			for _, sv := range subs {
				if sv.IsSnapshot || sv.Received || sv.Path == btrfs.SnapshotDir || strings.HasPrefix(sv.Path, btrfs.SnapshotDir+"/") ||
					dockerID.MatchString(filepath.Base(sv.Path)) || strings.Contains("/"+sv.Path+"/", "/btrfs/subvolumes/") ||
					under(filepath.Join(fs.Mountpoint, sv.Path), buddyDirs) || (sv.VisiblePath != "" && under(sv.VisiblePath, buddyDirs)) {
					continue
				}
				out = append(out, target{Kind: "btrfs", Mount: fs.Mountpoint, Path: sv.Path,
					Label: strings.TrimSuffix(fs.Mountpoint, "/") + " : /" + sv.Path})
			}
		}
	}
	if dss, err := zfs.ListDatasets(); err == nil {
		for _, ds := range dss {
			if dockerID.MatchString(filepath.Base(ds.Name)) || under(ds.Name, buddyDatasets) || under(ds.Mountpoint, buddyDirs) {
				continue
			}
			out = append(out, target{Kind: "zfs", Dataset: ds.Name, Label: ds.Name})
		}
	}
	return out, errs
}

type autosnapRunRequest struct {
	DryRun bool   `json:"dryRun"`
	Job    string `json:"job"` // run just this one (Job.Name()); empty = all
}

// handleAutosnapRun runs `snapmgr autosnap` as a child process: a dry run
// returns its output; a real run starts in the background and logs.
func handleAutosnapRun(w http.ResponseWriter, r *http.Request) {
	var req autosnapRunRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	self, err := os.Executable()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	args := []string{"autosnap"}
	if req.Job != "" {
		args = append(args, "--job", req.Job)
	}
	if req.DryRun {
		var out bytes.Buffer
		cmd := exec.Command(self, append(args, "--dry-run")...)
		cmd.Stdout, cmd.Stderr = &out, &out
		_ = cmd.Run()
		writeJSON(w, http.StatusOK, map[string]string{"output": out.String()})
		return
	}
	cmd := exec.Command(self, args...)
	if err := cmd.Start(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	go func() { _ = cmd.Wait() }()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "started"})
}

// handleAutosnapLog returns the last ?lines= lines of the autosnap log.
func handleAutosnapLog(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if n <= 0 || n > 5000 {
		n = 300
	}
	b, err := os.ReadFile(autosnap.DefaultLogFile)
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusOK, map[string]string{"log": ""})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	writeJSON(w, http.StatusOK, map[string]string{"log": strings.Join(lines, "\n")})
}

// ---- settings: destinations (we send to) and buddies (we receive from) ----

func handleGetSettings(w http.ResponseWriter, r *http.Request) {
	s, err := buddy.Load(SettingsFile())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if s.Destinations == nil {
		s.Destinations = []buddy.Destination{}
	}
	if s.Receive.Buddies == nil {
		s.Receive.Buddies = []buddy.Buddy{}
	}
	key, keyErr := buddy.OwnKey()
	usage := map[string]uint64{}
	stores := map[string]string{}
	for _, b := range s.Receive.Buddies {
		if b.Location == "" {
			continue
		}
		if store, _, err := buddy.StoreOf(b); err == nil {
			stores[b.Name] = store
		}
		if u, err := buddy.Used(b); err == nil {
			usage[b.Name] = u
		}
	}
	resp := map[string]any{"settings": s, "publicKey": key, "usage": usage, "stores": stores}
	if keyErr != nil {
		resp["publicKeyError"] = keyErr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var s buddy.Settings
	if err := readJSON(r, &s); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	for i, b := range s.Receive.Buddies {
		s.Receive.Buddies[i].Key = strings.TrimSpace(b.Key)
	}
	if err := buddy.Save(SettingsFile(), s); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := buddy.SyncAuthorizedKeys(s); err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("saved, but updating authorized_keys failed: "+err.Error()))
		return
	}
	// Apply quota changes to buddies that already have a zfs dataset here.
	for _, b := range s.Receive.Buddies {
		if store, ds, err := buddy.StoreOf(b); err == nil && store == "zfs" {
			if _, err := zfs.Mountpoint(ds); err == nil || !strings.Contains(err.Error(), "does not exist") {
				_ = buddy.ApplyZfsQuota(ds, b.QuotaGB)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

type testDestRequest struct {
	Name string `json:"name"`
}

// handleTestDestination asks a destination for its info: proves SSH,
// the key and snapmgr on the far side all work.
func handleTestDestination(w http.ResponseWriter, r *http.Request) {
	var req testDestRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s, err := buddy.Load(SettingsFile())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	d, ok := s.Destination(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, errors.New("save the destination first"))
		return
	}
	if _, err := buddy.OwnKey(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	info, err := buddy.Client{Dest: d}.Info()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// handleBuddyInventory lists what destination ?dest= stores for us.
func handleBuddyInventory(w http.ResponseWriter, r *http.Request) {
	s, err := buddy.Load(SettingsFile())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	d, ok := s.Destination(r.URL.Query().Get("dest"))
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("no such destination"))
		return
	}
	inv, err := buddy.Client{Dest: d}.Inventory()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	// Which local subvolume / dataset each backup is of (for restores):
	// the same name replication gives it.
	sources := map[string]target{}
	targets, _ := listTargets()
	for _, t := range targets {
		src := t.Dataset
		if t.Kind == "btrfs" {
			src = filepath.Base(t.Mount) + "/" + t.Path
		}
		sources[buddy.RemoteName(src)] = t
	}
	writeJSON(w, http.StatusOK, struct {
		buddy.Inventory
		Sources map[string]target `json:"sources"`
	}{inv, sources})
}

type buddyDeleteRequest struct {
	Dest  string `json:"dest"`
	Store string `json:"store"`
	Name  string `json:"name"`
	Snap  string `json:"snap"` // empty = the whole backup
}

// handleBuddyDelete removes one snapshot, or a whole backup, at a buddy.
func handleBuddyDelete(w http.ResponseWriter, r *http.Request) {
	var req buddyDeleteRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s, err := buddy.Load(SettingsFile())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	d, ok := s.Destination(req.Dest)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("no such destination"))
		return
	}
	c := buddy.Client{Dest: d}
	if req.Snap != "" {
		err = c.Destroy(req.Store, req.Name, req.Snap)
	} else {
		err = c.Forget(req.Store, req.Name)
	}
	if err != nil {
		if strings.Contains(err.Error(), "unknown request") || strings.HasSuffix(err.Error(), "bad request") {
			err = fmt.Errorf("%s runs an older snapmgr that can't do this; update it there", d.Name)
		}
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

type sendRequest struct {
	Kind    string `json:"kind"`
	Mount   string `json:"mount"`
	Path    string `json:"path"`
	Dataset string `json:"dataset"`
	Snap    string `json:"snap"`
	Dest    string `json:"dest"`   // buddy name, or
	Target  string `json:"target"` // a local dataset / btrfs folder
	DryRun  bool   `json:"dryRun"`
}

// handleSend sends one snapshot by hand, as `snapmgr autosnap --send`
// (logged with the scheduled runs). A dry run returns what it would do.
func handleSend(w http.ResponseWriter, r *http.Request) {
	var req sendRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if !buddy.SnapNameRe.MatchString(req.Snap) {
		writeError(w, http.StatusBadRequest, errors.New("only autosnap_ and manual_ snapshots can be sent; rename it to manual_<something> first"))
		return
	}
	if (req.Dest == "") == (req.Target == "") {
		writeError(w, http.StatusBadRequest, errors.New("pick a buddy or a local target"))
		return
	}
	self, err := os.Executable()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	args := []string{"autosnap", "--send", req.Snap, "--kind", req.Kind}
	if req.Kind == "zfs" {
		args = append(args, "--dataset", req.Dataset)
	} else {
		args = append(args, "--mount", req.Mount, "--path", req.Path)
	}
	if req.Dest != "" {
		args = append(args, "--to", req.Dest)
	} else {
		args = append(args, "--target", req.Target)
	}
	if req.DryRun {
		var out bytes.Buffer
		cmd := exec.Command(self, append(args, "--dry-run")...)
		cmd.Stdout, cmd.Stderr = &out, &out
		_ = cmd.Run()
		writeJSON(w, http.StatusOK, map[string]string{"output": out.String()})
		return
	}
	cmd := exec.Command(self, args...)
	if err := cmd.Start(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	go func() { _ = cmd.Wait() }()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "started"})
}

type restoreRequest struct {
	Dest    string `json:"dest"` // the buddy it comes from
	Kind    string `json:"kind"`
	Mount   string `json:"mount"`
	Path    string `json:"path"`
	Dataset string `json:"dataset"`
	Snap    string `json:"snap"`
	Name    string `json:"name"` // the backup's name at the buddy (when going somewhere new)
}

// anyDatasetRe also allows a pool's top dataset (cache).
var anyDatasetRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*(/[A-Za-z0-9][A-Za-z0-9_.:-]*)*$`)

var datasetNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*(/[A-Za-z0-9][A-Za-z0-9_.:-]*)+$`)

// handleRestore copies a snapshot back from a buddy, as `snapmgr autosnap
// --restore` (logged with the scheduled runs).
func handleRestore(w http.ResponseWriter, r *http.Request) {
	var req restoreRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if !buddy.SnapNameRe.MatchString(req.Snap) || req.Dest == "" || (req.Name != "" && !buddy.ValidRemoteName(req.Name)) {
		writeError(w, http.StatusBadRequest, errors.New("bad request"))
		return
	}
	switch req.Kind {
	case "zfs":
		if !datasetNameRe.MatchString(req.Dataset) {
			writeError(w, http.StatusBadRequest, errors.New("use a dataset name like cache/appdata"))
			return
		}
		pools, _ := zfs.ListPools()
		ok := false
		for _, pl := range pools {
			ok = ok || strings.HasPrefix(req.Dataset, pl.Name+"/")
		}
		if !ok {
			writeError(w, http.StatusBadRequest, fmt.Errorf("no zfs pool for %s here", req.Dataset))
			return
		}
	case "btrfs":
		p := strings.Trim(req.Path, "/")
		if p == "" || filepath.Clean(p) != p || strings.HasPrefix(p, "..") || p == btrfs.SnapshotDir || strings.HasPrefix(p, btrfs.SnapshotDir+"/") {
			writeError(w, http.StatusBadRequest, errors.New("use a folder name like test"))
			return
		}
		req.Path = p
		fss, err := btrfs.ListFilesystems()
		ok := false
		for _, fs := range fss {
			ok = ok || (err == nil && fs.Mountpoint == req.Mount)
		}
		if !ok {
			writeError(w, http.StatusBadRequest, fmt.Errorf("%s isn't a btrfs disk or pool here", req.Mount))
			return
		}
	default:
		writeError(w, http.StatusBadRequest, errors.New("bad kind"))
		return
	}
	self, err := os.Executable()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	args := []string{"autosnap", "--restore", req.Snap, "--from", req.Dest, "--kind", req.Kind}
	if req.Name != "" {
		args = append(args, "--name", req.Name)
	}
	if req.Kind == "zfs" {
		args = append(args, "--dataset", req.Dataset)
	} else {
		args = append(args, "--mount", req.Mount, "--path", req.Path)
	}
	cmd := exec.Command(self, args...)
	if err := cmd.Start(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	go func() { _ = cmd.Wait() }()
	name := req.Dataset + "_" + autosnap.RestoreName(req.Snap)
	if req.Kind == "btrfs" {
		name = filepath.Join(req.Mount, ".snapshots", req.Path, autosnap.RestoreName(req.Snap))
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "started", "to": name})
}

type localRestoreRequest struct {
	Kind     string `json:"kind"`
	Mount    string `json:"mount"`    // btrfs
	SnapPath string `json:"snapPath"` // btrfs: .snapshots/<path>/<snap>, from the top level
	Snapshot string `json:"snapshot"` // zfs: dataset@snap
}

// handleLocalRestore makes a writable copy of a local snapshot next to its
// source: btrfs <path>_restore_<stamp> (a snapshot), zfs
// <dataset>_restore_<stamp> (a clone). Nothing existing is changed.
func handleLocalRestore(w http.ResponseWriter, r *http.Request) {
	var req localRestoreRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	switch req.Kind {
	case "zfs":
		ds, snap, ok := strings.Cut(req.Snapshot, "@")
		if !ok || !anyDatasetRe.MatchString(ds) || snap == "" || strings.ContainsAny(snap, "/@ ") {
			writeError(w, http.StatusBadRequest, errors.New("bad snapshot name"))
			return
		}
		dest := ds + "_" + autosnap.RestoreName(snap)
		if !strings.Contains(ds, "/") {
			dest = ds + "/" + dest // a pool's top dataset: the copy goes inside it
		}
		if err := zfs.Clone(req.Snapshot, dest); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"to": dest})
	case "btrfs":
		p := strings.Trim(req.SnapPath, "/")
		parts := strings.Split(p, "/")
		if filepath.Clean(p) != p || len(parts) < 3 || parts[0] != btrfs.SnapshotDir || strings.Contains(p, "..") {
			writeError(w, http.StatusBadRequest, errors.New("only snapshots in .snapshots can be restored here"))
			return
		}
		top, err := btrfs.TopPath(req.Mount)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		snap := parts[len(parts)-1]
		src := strings.Join(parts[1:len(parts)-1], "/")
		dest := filepath.Join(top, src+"_"+autosnap.RestoreName(snap))
		if _, err := os.Stat(dest); err == nil {
			writeError(w, http.StatusConflict, fmt.Errorf("%s already exists", src+"_"+autosnap.RestoreName(snap)))
			return
		}
		if err := btrfs.CreateSnapshot(filepath.Join(top, p), dest, false); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"to": filepath.Join(req.Mount, src+"_"+autosnap.RestoreName(snap))})
	default:
		writeError(w, http.StatusBadRequest, errors.New("bad kind"))
	}
}
