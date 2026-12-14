package autosnap

import (
	"bytes"
	"io"
	"strings"
	"sync"
)

// sectionWriter lays the log out for reading: a header per run, a block
// per subvolume / dataset, then one line per action with an aligned verb
// and the full snapshot name. It takes lines as the log package writes
// them: "2006/01/02 15:04:05 message".
//
//	━━ run · 2026-12-14 15:36:51 · 1 of 1 jobs enabled
//
//	  ▸ btrfs  /mnt/disks/recon/test
//	    15:36:51  take    autosnap_2026-12-14_15-36-51_frequent
//	    15:36:51  to      ugreenRAID · native btrfs send
//	    15:36:51  send    autosnap_2026-12-14_15-36-51_frequent
//	    15:36:53  ✓ ok    5 kept, 1 taken, 0 pruned
//
//	━━ done · 2.051s · 1 ok, 0 failed
type sectionWriter struct {
	mu    sync.Mutex
	w     io.Writer
	inRun bool
	job   string
}

func (s *sectionWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out bytes.Buffer
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		s.format(&out, line)
	}
	if _, err := s.w.Write(out.Bytes()); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *sectionWriter) line(out *bytes.Buffer, clock, verb, text string) {
	out.WriteString("    " + clock + "  " + pad(verb, 7) + " " + text + "\n")
}

func pad(s string, n int) string {
	if l := len([]rune(s)); l < n {
		return s + strings.Repeat(" ", n-l)
	}
	return s
}

func (s *sectionWriter) format(out *bytes.Buffer, line string) {
	f := strings.SplitN(line, " ", 3)
	if len(f) < 3 || len(f[0]) != 10 || len(f[1]) != 8 {
		out.WriteString(line + "\n")
		return
	}
	date, clock, msg := strings.ReplaceAll(f[0], "/", "-"), f[1], f[2]
	switch {
	case strings.HasPrefix(msg, "run start: "):
		out.WriteString("\n━━ run · " + date + " " + clock + " · " + strings.TrimPrefix(msg, "run start: ") + "\n")
		s.inRun, s.job = true, ""
		return
	case strings.HasPrefix(msg, "run done in "):
		rest := strings.TrimPrefix(msg, "run done in ")
		rest = strings.Replace(rest, ": ", " · ", 1)
		out.WriteString("\n━━ done · " + rest + "\n")
		s.inRun, s.job = false, ""
		return
	}

	job, rest := "", msg
	if strings.HasPrefix(msg, "btrfs:") || strings.HasPrefix(msg, "zfs:") {
		if i := strings.Index(msg, ": "); i > 0 {
			job, rest = msg[:i], msg[i+2:]
		}
	}
	if job == "" {
		out.WriteString(date + " " + clock + "  " + msg + "\n")
		return
	}
	starts := strings.HasPrefix(rest, "send ") || strings.HasPrefix(rest, "rsync ") || strings.HasPrefix(rest, "restore ")
	if job != s.job || !s.inRun && starts {
		if !s.inRun {
			what := "manual send"
			if strings.HasPrefix(rest, "restore ") {
				what = "restore"
			}
			out.WriteString("\n━━ " + what + " · " + date + " " + clock + "\n")
		}
		kind, path, _ := strings.Cut(job, ":")
		out.WriteString("\n  ▸ " + pad(kind, 5) + "  " + path + "\n")
		s.job = job
	}

	// Lines that merge with the one before.
	switch {
	case strings.HasPrefix(rest, "take "):
		s.line(out, clock, "take", strings.TrimPrefix(rest, "take "))
		return
	case strings.HasPrefix(rest, "prune ") && strings.Contains(rest, ": "):
		what, err, _ := strings.Cut(strings.TrimPrefix(rest, "prune "), ": ")
		s.line(out, clock, "✗ prune", strings.Replace(what, " on ", " at ", 1)+": "+err)
		return
	case strings.HasPrefix(rest, "prune ") && strings.Contains(rest, " on "):
		what, where, _ := strings.Cut(strings.TrimPrefix(rest, "prune "), " on ")
		s.line(out, clock, "prune", what+" at "+strings.SplitN(where, ":", 2)[0])
		return
	case strings.HasPrefix(rest, "prune "):
		s.line(out, clock, "prune", strings.TrimPrefix(rest, "prune "))
		return
	}
	switch {
	case strings.HasPrefix(rest, "-> "):
		// "-> ugreenRAID using native btrfs send"
		dest, how, _ := strings.Cut(strings.TrimPrefix(rest, "-> "), " using ")
		s.line(out, clock, "to", dest+" · "+how)
	case strings.HasPrefix(rest, "send "):
		// "send X (full|from Y) -> T[, manual]"
		body := strings.TrimPrefix(rest, "send ")
		hand := strings.HasSuffix(body, ", manual")
		body = strings.TrimSuffix(body, ", manual")
		what, target, _ := strings.Cut(body, " -> ")
		what, _, _ = strings.Cut(what, " (")
		if hand || !s.inRun {
			what += " → " + target
		}
		s.line(out, clock, "send", what)
	case strings.HasPrefix(rest, "progress "):
		s.line(out, clock, "…", strings.TrimPrefix(rest, "progress "))
	case strings.HasPrefix(rest, "moved "):
		s.line(out, clock, "moved", strings.TrimPrefix(rest, "moved "))
	case strings.HasPrefix(rest, "rsync "):
		body := strings.TrimSuffix(strings.TrimPrefix(rest, "rsync "), ", manual")
		what, target, _ := strings.Cut(body, " -> ")
		if !s.inRun {
			what += " → " + target
		}
		s.line(out, clock, "rsync", what)
	case strings.HasPrefix(rest, "ok, "):
		ok := strings.TrimPrefix(rest, "ok, ")
		ok = strings.Replace(ok, " autosnaps kept", " kept", 1)
		s.line(out, clock, "✓ ok", ok)
	case strings.HasPrefix(rest, "ERROR "):
		e := strings.TrimPrefix(rest, "ERROR ")
		if strings.HasPrefix(e, "-> ") {
			e = "→ " + strings.TrimPrefix(e, "-> ")
		}
		s.line(out, clock, "✗ ERROR", e)
	case strings.HasPrefix(rest, "sent "):
		s.line(out, clock, "✓ sent", strings.TrimPrefix(rest, "sent "))
	case strings.HasPrefix(rest, "restored "):
		_, dest, _ := strings.Cut(rest, " to ")
		s.line(out, clock, "✓ done", "→ "+dest)
	case strings.HasPrefix(rest, "restore "):
		s.line(out, clock, "restore", strings.Replace(strings.TrimPrefix(rest, "restore "), " -> ", " → ", 1))
	default:
		s.line(out, clock, "", rest)
	}
}
