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
	"snapmgr/internal/zfs"
)

// Snapshot jobs (autosnap): edited here, run by cron via `snapmgr autosnap`.

func jobsFile() string {
	if p := os.Getenv("SNAPMGR_JOBS"); p != "" {
		return p
	}
	return autosnap.DefaultJobsFile
}

func handleAutosnapGetJobs(w http.ResponseWriter, r *http.Request) {
	cfg, err := autosnap.Load(jobsFile())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if cfg.Jobs == nil {
		cfg.Jobs = []autosnap.Job{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": cfg.Jobs, "defaultKeep": autosnap.DefaultKeep})
}

func handleAutosnapSaveJobs(w http.ResponseWriter, r *http.Request) {
	var cfg autosnap.Config
	if err := readJSON(r, &cfg); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := autosnap.Save(jobsFile(), cfg); err != nil {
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
