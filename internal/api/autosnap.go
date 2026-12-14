package api

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"os/exec"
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

func handleAutosnapTargets(w http.ResponseWriter, r *http.Request) {
	out := []target{}
	var errs []string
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
				if sv.IsSnapshot || sv.Path == btrfs.SnapshotDir || strings.HasPrefix(sv.Path, btrfs.SnapshotDir+"/") {
					continue
				}
				out = append(out, target{Kind: "btrfs", Mount: fs.Mountpoint, Path: sv.Path,
					Label: strings.TrimSuffix(fs.Mountpoint, "/") + " : /" + sv.Path})
			}
		}
	}
	if dss, err := zfs.ListDatasets(); err == nil {
		for _, ds := range dss {
			out = append(out, target{Kind: "zfs", Dataset: ds.Name, Label: ds.Name})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out, "errors": errs})
}

type autosnapRunRequest struct {
	DryRun bool `json:"dryRun"`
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
	if req.DryRun {
		var out bytes.Buffer
		cmd := exec.Command(self, "autosnap", "--dry-run")
		cmd.Stdout, cmd.Stderr = &out, &out
		_ = cmd.Run()
		writeJSON(w, http.StatusOK, map[string]string{"output": out.String()})
		return
	}
	cmd := exec.Command(self, "autosnap")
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
