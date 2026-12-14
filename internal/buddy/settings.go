// Package buddy lets two snapmgr servers back each other up over SSH.
//
// The sender lists "destinations" (buddy servers it sends to). The
// receiver lists "buddies" (name + public key + quota) it accepts. Each
// buddy key is added to root's authorized_keys with a forced command
// (`snapmgr receive --buddy NAME`), so a sender can only list, receive and
// prune autosnaps inside its own space on the receiver: no shell, and it
// never chooses paths there.
package buddy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// File locations on Unraid.
const (
	DefaultSettingsFile = "/boot/config/plugins/snapmgr/settings.json"
	KeyDir              = "/boot/config/plugins/snapmgr/ssh"

	Binary = "/usr/local/emhttp/plugins/snapmgr/snapmgr"
)

// AuthorizedKeysFile is root's authorized_keys (a var for tests).
var AuthorizedKeysFile = "/root/.ssh/authorized_keys"

// Destination is a buddy server this server sends to.
type Destination struct {
	Name string `json:"name"`
	Host string `json:"host"` // hostname or IP; we log in as root
	Port int    `json:"port"` // SSH port, 0 = 22
}

// Buddy is someone allowed to send backups to this server.
type Buddy struct {
	Name    string `json:"name"`
	Key     string `json:"key"`     // their snapmgr public key
	QuotaGB int    `json:"quotaGB"` // 0 = no limit
	Enabled bool   `json:"enabled"`
	// Type is how their backups are kept here: "zfs" (Location is a
	// dataset), "btrfs" (a folder on btrfs) or "rsync" (a folder on any
	// filesystem, hardlink copies).
	Type     string `json:"type"`
	Location string `json:"location"`
}

// Receive is this server's side as a backup buddy.
type Receive struct {
	Enabled bool    `json:"enabled"`
	Buddies []Buddy `json:"buddies"`
}

// Settings is settings.json.
type Settings struct {
	Destinations []Destination `json:"destinations"`
	Receive      Receive       `json:"receive"`
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$`)
var hostRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.:-]*$`)
var datasetRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]*$`)

// Destination looks one up by name.
func (s Settings) Destination(name string) (Destination, bool) {
	for _, d := range s.Destinations {
		if d.Name == name {
			return d, true
		}
	}
	return Destination{}, false
}

// Buddy looks one up by name.
func (s Settings) Buddy(name string) (Buddy, bool) {
	for _, b := range s.Receive.Buddies {
		if b.Name == name {
			return b, true
		}
	}
	return Buddy{}, false
}

// Validate checks settings before they're saved.
func (s Settings) Validate() error {
	seen := map[string]bool{}
	for _, d := range s.Destinations {
		if !nameRe.MatchString(d.Name) {
			return fmt.Errorf("destination name %q: use letters, digits, _ and - (max 40)", d.Name)
		}
		if seen[d.Name] {
			return fmt.Errorf("two destinations named %q", d.Name)
		}
		seen[d.Name] = true
		if !hostRe.MatchString(d.Host) {
			return fmt.Errorf("destination %s: bad host %q", d.Name, d.Host)
		}
		if d.Port < 0 || d.Port > 65535 {
			return fmt.Errorf("destination %s: bad port", d.Name)
		}
	}
	r := s.Receive
	seen = map[string]bool{}
	locs := map[string]string{}
	for _, b := range r.Buddies {
		if !nameRe.MatchString(b.Name) {
			return fmt.Errorf("buddy name %q: use letters, digits, _ and - (max 40)", b.Name)
		}
		if seen[b.Name] {
			return fmt.Errorf("two buddies named %q", b.Name)
		}
		seen[b.Name] = true
		if _, err := ParseKey(b.Key); err != nil {
			return fmt.Errorf("buddy %s: %w", b.Name, err)
		}
		if b.QuotaGB < 0 {
			return fmt.Errorf("buddy %s: quota can't be negative", b.Name)
		}
		loc := strings.TrimRight(b.Location, "/")
		switch {
		case loc == "" && b.Enabled && r.Enabled:
			return fmt.Errorf("buddy %s: set where their backups go", b.Name)
		case loc == "":
		case b.Type == "zfs":
			if !datasetRe.MatchString(loc) || strings.Contains(loc, "@") || !strings.Contains(loc, "/") {
				return fmt.Errorf("buddy %s: zfs needs a dataset like tank/backups/%s", b.Name, b.Name)
			}
		case b.Type == "btrfs" || b.Type == "rsync":
			if !strings.HasPrefix(loc, "/") || filepath.Clean(loc) != loc || strings.Count(loc, "/") < 2 {
				return fmt.Errorf("buddy %s: %s needs a full folder path like /mnt/disk3/backups/%s", b.Name, b.Type, b.Name)
			}
		default:
			return fmt.Errorf("buddy %s: pick zfs, btrfs or rsync", b.Name)
		}
		if other, ok := locs[loc]; ok && loc != "" {
			return fmt.Errorf("buddies %s and %s can't share %s", other, b.Name, loc)
		}
		locs[loc] = b.Name
	}
	return nil
}

// Load reads settings; a missing file means defaults.
func Load(path string) (Settings, error) {
	var s Settings
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

// Save validates and writes settings atomically.
func Save(path string, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// RemoteName turns a source (zfs dataset, or btrfs pool/disk name + path)
// into the path it gets on a buddy, keeping its layout: "cache/appdata"
// stays "cache/appdata", "recon/@snaps" becomes "recon/snaps". Each part
// is reduced to safe characters and can't look like a snapshot.
func RemoteName(s string) string {
	var parts []string
	for _, p := range strings.Split(s, "/") {
		b := []byte(p)
		for i, c := range b {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
				b[i] = '_'
			}
		}
		p = strings.TrimLeft(string(b), "._-")
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "autosnap_") {
			p = "autosnap-" + p[len("autosnap_"):]
		}
		if len(p) > 100 {
			p = p[:100]
		}
		parts = append(parts, p)
	}
	if len(parts) > 16 {
		parts = parts[:16]
	}
	if len(parts) == 0 {
		return "root"
	}
	return strings.Join(parts, "/")
}

// ValidRemoteName reports whether name is a path RemoteName could make.
func ValidRemoteName(name string) bool {
	if len(name) > 1700 {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > 16 {
		return false
	}
	for _, p := range parts {
		if !remotePartRe.MatchString(p) || strings.HasPrefix(p, "autosnap_") {
			return false
		}
	}
	return true
}

var remotePartRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
