package buddy

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var keyTypes = map[string]bool{
	"ssh-ed25519": true, "ssh-rsa": true,
	"ecdsa-sha2-nistp256": true, "ecdsa-sha2-nistp384": true, "ecdsa-sha2-nistp521": true,
	"sk-ssh-ed25519@openssh.com": true,
}
var keyBlobRe = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,3}$`)

// ParseKey checks a pasted public key and returns "type blob" (comment
// and anything else dropped, so no authorized_keys options sneak in).
func ParseKey(s string) (string, error) {
	f := strings.Fields(strings.TrimSpace(s))
	if len(f) < 2 || !keyTypes[f[0]] || !keyBlobRe.MatchString(f[1]) || len(f[1]) < 60 {
		return "", errors.New("not a valid SSH public key (paste the whole line, e.g. ssh-ed25519 AAAA… snapmgr@tower)")
	}
	return f[0] + " " + f[1], nil
}

// OwnKey returns this server's snapmgr public key, creating the key pair
// on first use. Destinations log in with it.
func OwnKey() (string, error) {
	priv := filepath.Join(KeyDir, "id_ed25519")
	if _, err := os.Stat(priv); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(KeyDir, 0o700); err != nil {
			return "", err
		}
		host, _ := os.Hostname()
		out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "snapmgr@"+host, "-f", priv).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("ssh-keygen: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	b, err := os.ReadFile(priv + ".pub")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

const (
	blockStart = "# BEGIN snapmgr buddies (managed by snapmgr, edit in its Settings tab)"
	blockEnd   = "# END snapmgr buddies"
)

// SyncAuthorizedKeys rewrites snapmgr's block in root's authorized_keys so
// it holds exactly the enabled buddies (or nothing when receiving is off).
// Lines outside the block are kept as they are.
func SyncAuthorizedKeys(s Settings) error {
	old, err := os.ReadFile(AuthorizedKeysFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var keep []string
	in := false
	for _, l := range strings.Split(strings.TrimRight(string(old), "\n"), "\n") {
		switch {
		case l == blockStart:
			in = true
		case l == blockEnd:
			in = false
		case !in && l != "":
			keep = append(keep, l)
		}
	}
	var block []string
	if s.Receive.Enabled {
		for _, b := range s.Receive.Buddies {
			key, err := ParseKey(b.Key)
			if !b.Enabled || err != nil {
				continue
			}
			block = append(block, fmt.Sprintf(`command="%s receive --buddy %s",restrict %s snapmgr-buddy:%s`, Binary, b.Name, key, b.Name))
		}
	}
	lines := keep
	if len(block) > 0 {
		lines = append(lines, blockStart)
		lines = append(lines, block...)
		lines = append(lines, blockEnd)
	}
	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	if content == string(old) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(AuthorizedKeysFile), 0o700); err != nil {
		return err
	}
	tmp := AuthorizedKeysFile + ".snapmgr.tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, AuthorizedKeysFile)
}
