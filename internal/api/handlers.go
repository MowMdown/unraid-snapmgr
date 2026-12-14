// Package api exposes the btrfs and zfs packages over a small JSON HTTP
// API consumed by the bundled web UI.
package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"strings"

	"snapmgr/internal/btrfs"
	"snapmgr/internal/diskutil"
	"snapmgr/internal/zfs"
)

// NewMux builds the full HTTP mux for the API (routes only, no static
// files -- those are wired up separately in main.go).
func NewMux() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/btrfs/filesystems", handleBtrfsFilesystems)
	mux.HandleFunc("GET /api/btrfs/subvolumes", handleBtrfsSubvolumes)
	mux.HandleFunc("POST /api/btrfs/subvolumes", handleBtrfsCreateSubvolume)
	mux.HandleFunc("DELETE /api/btrfs/subvolumes", handleBtrfsDelete)
	mux.HandleFunc("GET /api/btrfs/show", handleBtrfsShow)
	mux.HandleFunc("POST /api/btrfs/snapshots", handleBtrfsCreateSnapshot)
	mux.HandleFunc("POST /api/btrfs/rename", handleBtrfsRename)
	mux.HandleFunc("POST /api/btrfs/set-default", handleBtrfsSetDefault)
	mux.HandleFunc("GET /api/btrfs/properties", handleBtrfsGetProperties)
	mux.HandleFunc("POST /api/btrfs/properties", handleBtrfsSetProperty)

	mux.HandleFunc("GET /api/zfs/pools", handleZfsPools)
	mux.HandleFunc("GET /api/zfs/datasets", handleZfsDatasets)
	mux.HandleFunc("POST /api/zfs/datasets", handleZfsCreateDataset)
	mux.HandleFunc("DELETE /api/zfs/datasets", handleZfsDeleteDataset)
	mux.HandleFunc("POST /api/zfs/datasets/rename", handleZfsRenameDataset)
	mux.HandleFunc("GET /api/zfs/snapshots", handleZfsSnapshots)
	mux.HandleFunc("POST /api/zfs/snapshots", handleZfsCreateSnapshot)
	mux.HandleFunc("DELETE /api/zfs/snapshots", handleZfsDelete)
	mux.HandleFunc("POST /api/zfs/snapshots/rename", handleZfsRename)
	mux.HandleFunc("GET /api/zfs/properties", handleZfsGetProperties)
	mux.HandleFunc("POST /api/zfs/properties", handleZfsSetProperty)
	mux.HandleFunc("POST /api/zfs/properties/inherit", handleZfsInheritProperty)
	mux.HandleFunc("GET /api/btrfs/folders", handleBtrfsFolders)
	mux.HandleFunc("POST /api/btrfs/convert", handleBtrfsConvert)
	mux.HandleFunc("GET /api/zfs/folders", handleZfsFolders)
	mux.HandleFunc("POST /api/zfs/convert", handleZfsConvert)
	mux.HandleFunc("GET /api/autosnap/jobs", handleAutosnapGetJobs)
	mux.HandleFunc("PUT /api/autosnap/jobs", handleAutosnapSaveJobs)
	mux.HandleFunc("GET /api/autosnap/targets", handleAutosnapTargets)
	mux.HandleFunc("POST /api/autosnap/run", handleAutosnapRun)
	mux.HandleFunc("GET /api/autosnap/log", handleAutosnapLog)
	mux.HandleFunc("GET /api/settings", handleGetSettings)
	mux.HandleFunc("PUT /api/settings", handleSaveSettings)
	mux.HandleFunc("POST /api/settings/test-destination", handleTestDestination)
	mux.HandleFunc("GET /api/buddies/inventory", handleBuddyInventory)
	mux.HandleFunc("POST /api/buddies/delete", handleBuddyDelete)
	mux.HandleFunc("POST /api/send", handleSend)
	mux.HandleFunc("POST /api/restore", handleRestore)
	mux.HandleFunc("POST /api/restore-local", handleLocalRestore)
	mux.HandleFunc("GET /api/zfs/pool-properties", handleZfsGetPoolProperties)
	mux.HandleFunc("POST /api/zfs/pool-properties", handleZfsSetPoolProperty)

	mux.HandleFunc("GET /api/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	return mux
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write json: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// safeJoin joins base and rel, and rejects any result that would escape
// base (e.g. via "..") -- used to keep snapshot destinations confined to
// the filesystem the user picked.
func safeJoin(base, rel string) (string, error) {
	cleanRel := filepath.Clean("/" + rel)
	joined := filepath.Join(base, cleanRel)
	baseClean := filepath.Clean(base)
	basePrefix := baseClean
	if !strings.HasSuffix(basePrefix, string(filepath.Separator)) {
		basePrefix += string(filepath.Separator)
	}
	if joined != baseClean && !strings.HasPrefix(joined, basePrefix) {
		return "", errors.New("path escapes filesystem root")
	}
	return joined, nil
}

// ---- btrfs handlers ----

func handleBtrfsFilesystems(w http.ResponseWriter, r *http.Request) {
	fss, err := btrfs.ListFilesystems()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, fss)
}

func handleBtrfsSubvolumes(w http.ResponseWriter, r *http.Request) {
	mount := r.URL.Query().Get("mount")
	if mount == "" {
		writeError(w, http.StatusBadRequest, errors.New("missing mount query param"))
		return
	}
	subs, err := btrfs.ListSubvolumes(mount)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, subs)
}

func handleBtrfsShow(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeError(w, http.StatusBadRequest, errors.New("missing path query param"))
		return
	}
	out, err := btrfs.Show(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": out})
}

type btrfsCreateSubvolumeRequest struct {
	Mount   string `json:"mount"`
	RelPath string `json:"relPath"`
}

func handleBtrfsCreateSubvolume(w http.ResponseWriter, r *http.Request) {
	var req btrfsCreateSubvolumeRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Mount == "" || req.RelPath == "" {
		writeError(w, http.StatusBadRequest, errors.New("mount and relPath are required"))
		return
	}
	top, err := btrfs.TopPath(req.Mount)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	dest, err := safeJoin(top, req.RelPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := btrfs.CreateSubvolume(dest); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"absPath": dest})
}

type btrfsSetDefaultRequest struct {
	Mount string `json:"mount"`
	ID    int    `json:"id"`
}

func handleBtrfsSetDefault(w http.ResponseWriter, r *http.Request) {
	var req btrfsSetDefaultRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Mount == "" {
		writeError(w, http.StatusBadRequest, errors.New("mount is required"))
		return
	}
	if err := btrfs.SetDefaultSubvolume(req.Mount, req.ID); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "default subvolume updated"})
}

func handleBtrfsGetProperties(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeError(w, http.StatusBadRequest, errors.New("missing path query param"))
		return
	}
	props, err := btrfs.ListProperties(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, props)
}

type btrfsSetPropertyRequest struct {
	Path  string `json:"path"`
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

func handleBtrfsSetProperty(w http.ResponseWriter, r *http.Request) {
	var req btrfsSetPropertyRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Path == "" || req.Type == "" || req.Name == "" {
		writeError(w, http.StatusBadRequest, errors.New("path, type and name are required"))
		return
	}
	if err := btrfs.SetProperty(req.Path, req.Type, req.Name, req.Value); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "property set"})
}

// Snapshots always go to <top>/.snapshots/<source path>/<timestamp>.
type btrfsSnapshotRequest struct {
	Mount         string `json:"mount"`
	SourceRelPath string `json:"sourceRelPath"`
	ReadOnly      bool   `json:"readOnly"`
}

func handleBtrfsCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	var req btrfsSnapshotRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Mount == "" || req.SourceRelPath == "" {
		writeError(w, http.StatusBadRequest, errors.New("mount and sourceRelPath are required"))
		return
	}
	top, err := btrfs.TopPath(req.Mount)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	src, err := safeJoin(top, req.SourceRelPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	dest, err := btrfs.SnapshotToStore(top, src, req.ReadOnly)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"path": dest})
}

type btrfsDeleteRequest struct {
	AbsPath string `json:"absPath"`
}

func handleBtrfsDelete(w http.ResponseWriter, r *http.Request) {
	var req btrfsDeleteRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.AbsPath == "" {
		writeError(w, http.StatusBadRequest, errors.New("absPath is required"))
		return
	}
	if err := btrfs.DeleteSubvolume(req.AbsPath); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// Rename paths are relative to the top-level subvolume, like sv.path.
type btrfsRenameRequest struct {
	Mount      string `json:"mount"`
	OldRelPath string `json:"oldRelPath"`
	NewRelPath string `json:"newRelPath"`
}

func handleBtrfsRename(w http.ResponseWriter, r *http.Request) {
	var req btrfsRenameRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Mount == "" || req.OldRelPath == "" || req.NewRelPath == "" {
		writeError(w, http.StatusBadRequest, errors.New("mount, oldRelPath and newRelPath are required"))
		return
	}
	top, err := btrfs.TopPath(req.Mount)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	oldPath, err := safeJoin(top, req.OldRelPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	newPath, err := safeJoin(top, req.NewRelPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := btrfs.RenameSubvolume(oldPath, newPath); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "renamed"})
}

// ---- zfs handlers ----

func handleZfsPools(w http.ResponseWriter, r *http.Request) {
	pools, err := zfs.ListPools()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, pools)
}

func handleZfsDatasets(w http.ResponseWriter, r *http.Request) {
	datasets, err := zfs.ListDatasets()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, datasets)
}

func handleZfsSnapshots(w http.ResponseWriter, r *http.Request) {
	dataset := r.URL.Query().Get("dataset")
	snaps, err := zfs.ListSnapshots(dataset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, snaps)
}

type zfsCreateDatasetRequest struct {
	Name       string            `json:"name"`
	Properties map[string]string `json:"properties"`
}

func handleZfsCreateDataset(w http.ResponseWriter, r *http.Request) {
	var req zfsCreateDatasetRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, errors.New("name is required"))
		return
	}
	if err := zfs.CreateDataset(req.Name, req.Properties); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"name": req.Name})
}

type zfsDeleteDatasetRequest struct {
	Name string `json:"name"`
}

func handleZfsDeleteDataset(w http.ResponseWriter, r *http.Request) {
	var req zfsDeleteDatasetRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, errors.New("name is required"))
		return
	}
	if err := zfs.DeleteDataset(req.Name); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

type zfsRenameDatasetRequest struct {
	OldName string `json:"oldName"`
	NewName string `json:"newName"`
}

func handleZfsRenameDataset(w http.ResponseWriter, r *http.Request) {
	var req zfsRenameDatasetRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.OldName == "" || req.NewName == "" {
		writeError(w, http.StatusBadRequest, errors.New("oldName and newName are required"))
		return
	}
	if err := zfs.RenameDataset(req.OldName, req.NewName); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "renamed"})
}

func handleZfsGetProperties(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, errors.New("missing name query param"))
		return
	}
	props, err := zfs.GetProperties(name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, props)
}

type zfsSetPropertyRequest struct {
	Name     string `json:"name"`
	Property string `json:"property"`
	Value    string `json:"value"`
}

func handleZfsSetProperty(w http.ResponseWriter, r *http.Request) {
	var req zfsSetPropertyRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Name == "" || req.Property == "" {
		writeError(w, http.StatusBadRequest, errors.New("name and property are required"))
		return
	}
	if err := zfs.SetProperty(req.Name, req.Property, req.Value); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "property set"})
}

type zfsInheritPropertyRequest struct {
	Name      string `json:"name"`
	Property  string `json:"property"`
	Recursive bool   `json:"recursive"`
}

func handleZfsInheritProperty(w http.ResponseWriter, r *http.Request) {
	var req zfsInheritPropertyRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Name == "" || req.Property == "" {
		writeError(w, http.StatusBadRequest, errors.New("name and property are required"))
		return
	}
	if err := zfs.InheritProperty(req.Name, req.Property, req.Recursive); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "property reset to inherited value"})
}

type zfsSnapshotRequest struct {
	Dataset   string `json:"dataset"`
	Name      string `json:"name"`
	Recursive bool   `json:"recursive"`
}

func handleZfsCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	var req zfsSnapshotRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Dataset == "" || req.Name == "" {
		writeError(w, http.StatusBadRequest, errors.New("dataset and name are required"))
		return
	}
	if err := zfs.CreateSnapshot(req.Dataset, req.Name, req.Recursive); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"name": req.Dataset + "@" + req.Name})
}

type zfsDeleteRequest struct {
	Name string `json:"name"`
}

func handleZfsDelete(w http.ResponseWriter, r *http.Request) {
	var req zfsDeleteRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, errors.New("name is required"))
		return
	}
	if err := zfs.DeleteSnapshot(req.Name); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

type zfsRenameRequest struct {
	OldName string `json:"oldName"`
	NewName string `json:"newName"`
}

func handleZfsRename(w http.ResponseWriter, r *http.Request) {
	var req zfsRenameRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.OldName == "" || req.NewName == "" {
		writeError(w, http.StatusBadRequest, errors.New("oldName and newName are required"))
		return
	}
	if err := zfs.RenameSnapshot(req.OldName, req.NewName); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "renamed"})
}

func handleZfsGetPoolProperties(w http.ResponseWriter, r *http.Request) {
	pool := r.URL.Query().Get("pool")
	if pool == "" {
		writeError(w, http.StatusBadRequest, errors.New("missing pool query param"))
		return
	}
	props, err := zfs.GetPoolProperties(pool)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, props)
}

type zfsSetPoolPropertyRequest struct {
	Pool     string `json:"pool"`
	Property string `json:"property"`
	Value    string `json:"value"`
}

func handleZfsSetPoolProperty(w http.ResponseWriter, r *http.Request) {
	var req zfsSetPoolPropertyRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Pool == "" || req.Property == "" {
		writeError(w, http.StatusBadRequest, errors.New("pool and property are required"))
		return
	}
	if err := zfs.SetPoolProperty(req.Pool, req.Property, req.Value); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "property set"})
}

// ---- convert folder -> subvolume / dataset ----

func handleBtrfsFolders(w http.ResponseWriter, r *http.Request) {
	top, err := btrfs.TopPath(r.URL.Query().Get("mount"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	dir, err := safeJoin(top, r.URL.Query().Get("relPath"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	folders, err := diskutil.ListFolders(dir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, folders)
}

type btrfsConvertRequest struct {
	Mount   string `json:"mount"`
	RelPath string `json:"relPath"`
}

func handleBtrfsConvert(w http.ResponseWriter, r *http.Request) {
	var req btrfsConvertRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	top, err := btrfs.TopPath(req.Mount)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	path, err := safeJoin(top, req.RelPath)
	if err != nil || path == filepath.Clean(top) {
		writeError(w, http.StatusBadRequest, errors.New("pick a folder inside the filesystem"))
		return
	}
	old, err := btrfs.ConvertToSubvolume(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "converted", "path": path, "old": old})
}

func handleZfsFolders(w http.ResponseWriter, r *http.Request) {
	mp, err := zfs.Mountpoint(r.URL.Query().Get("dataset"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	folders, err := diskutil.ListFolders(mp)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, folders)
}

type zfsConvertRequest struct {
	Dataset string `json:"dataset"`
	Folder  string `json:"folder"`
}

func handleZfsConvert(w http.ResponseWriter, r *http.Request) {
	var req zfsConvertRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Dataset == "" || req.Folder == "" {
		writeError(w, http.StatusBadRequest, errors.New("dataset and folder are required"))
		return
	}
	old, err := zfs.ConvertToDataset(req.Dataset, req.Folder)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "converted", "dataset": req.Dataset + "/" + req.Folder, "old": old})
}
