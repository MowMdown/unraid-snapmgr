package autosnap

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"sync"
)

// sectionWriter lays the log out for reading: a header per run, a block
// per subvolume / dataset, one aligned verb per line, short snapshot
// names, and back-to-back takes / prunes merged into one line. It takes
// lines as the log package writes them: "2006/01/02 15:04:05 message".
//
//	━━ run · 2026-12-14 15:36:51 · 1 of 1 jobs enabled
//
//	  ▸ btrfs  /mnt/disks/recon/test
//	    15:36:51  took    frequent, hourly, daily, weekly, monthly
//	    15:36:51  to      ugreenRAID (native btrfs send)
//	    15:36:51  send    frequent 15:36:51 · full
//	    15:36:53  ✓ ok    5 kept, 5 taken, 0 pruned
//
//	━━ done · 2.051s · 1 ok, 0 failed
//
// Sends stay one line each, written as they start, so a long transfer
// shows in the log while it runs. Call Flush before exiting.
type sectionWriter struct {
	mu    sync.Mutex
	w     io.Writer
	inRun bool
	job   string
	// merge: back-to-back lines of one kind ("took", "prune", "prune at X")
	mKind, mClock string
	mPrefix       string // text before the items
	mItems        []string
	date          string // of the line being written (for short names)
}

var manualName = regexp.MustCompile(`manual_(\d{4})-(\d\d)-(\d\d)_(\d\d)[-:](\d\d)[-:](\d\d)\b`)

var autosnapName = regexp.MustCompile(`autosnap_(\d{4})-(\d\d)-(\d\d)_(\d\d)[-:](\d\d)[-:](\d\d)_([a-z]+)`)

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

// Flush writes a merged line still waiting.
func (s *sectionWriter) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out bytes.Buffer
	s.flush(&out)
	_, _ = s.w.Write(out.Bytes())
}

func (s *sectionWriter) flush(out *bytes.Buffer) {
	if s.mKind == "" {
		return
	}
	verb, _, _ := strings.Cut(s.mKind, "@")
	s.line(out, s.mClock, verb, s.mPrefix+strings.Join(s.mItems, ", "))
	s.mKind, s.mPrefix, s.mItems = "", "", nil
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

// short turns autosnap_2026-12-14_15-36-51_frequent into "frequent
// 15:36:51" (with the date if it isn't today's).
func (s *sectionWriter) short(text string) string {
	text = manualName.ReplaceAllStringFunc(text, func(m string) string {
		g := manualName.FindStringSubmatch(m)
		when := g[4] + ":" + g[5] + ":" + g[6]
		if d := g[1] + "-" + g[2] + "-" + g[3]; d != s.date {
			when = d + " " + when
		}
		return "manual " + when
	})
	return autosnapName.ReplaceAllStringFunc(text, func(m string) string {
		g := autosnapName.FindStringSubmatch(m)
		when := g[4] + ":" + g[5] + ":" + g[6]
		if d := g[1] + "-" + g[2] + "-" + g[3]; d != s.date {
			when = d + " " + when
		}
		return g[7] + " " + when
	})
}

func (s *sectionWriter) format(out *bytes.Buffer, line string) {
	f := strings.SplitN(line, " ", 3)
	if len(f) < 3 || len(f[0]) != 10 || len(f[1]) != 8 {
		s.flush(out)
		out.WriteString(line + "\n")
		return
	}
	date, clock, msg := strings.ReplaceAll(f[0], "/", "-"), f[1], f[2]
	s.date = date
	switch {
	case strings.HasPrefix(msg, "run start: "):
		s.flush(out)
		out.WriteString("\n━━ run · " + date + " " + clock + " · " + strings.TrimPrefix(msg, "run start: ") + "\n")
		s.inRun, s.job = true, ""
		return
	case strings.HasPrefix(msg, "run done in "):
		s.flush(out)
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
		s.flush(out)
		out.WriteString(date + " " + clock + "  " + msg + "\n")
		return
	}
	starts := strings.HasPrefix(rest, "send ") || strings.HasPrefix(rest, "rsync ") || strings.HasPrefix(rest, "restore ")
	if job != s.job || !s.inRun && starts {
		s.flush(out)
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
	merge := func(kind, item string) {
		if s.mKind != kind {
			s.flush(out)
			s.mKind, s.mClock = kind, clock
		}
		s.mItems = append(s.mItems, item)
	}
	switch {
	case strings.HasPrefix(rest, "take "):
		name := strings.TrimPrefix(rest, "take ")
		if g := autosnapName.FindStringSubmatch(name); g != nil {
			name = g[7] // taken now: the period says it
		}
		merge("took", name)
		return
	case strings.HasPrefix(rest, "prune ") && strings.Contains(rest, ": "):
		s.flush(out)
		what, err, _ := strings.Cut(strings.TrimPrefix(rest, "prune "), ": ")
		s.line(out, clock, "✗ prune", s.short(strings.Replace(what, " on ", " at ", 1))+": "+err)
		return
	case strings.HasPrefix(rest, "prune "):
		what, where, remote := strings.Cut(strings.TrimPrefix(rest, "prune "), " on ")
		if remote {
			at := strings.SplitN(where, ":", 2)[0]
			merge("prune@"+at, s.short(what))
			s.mPrefix = "at " + at + ": "
		} else {
			merge("prune", s.short(what))
		}
		return
	}
	s.flush(out)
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
		what = strings.Replace(strings.Replace(what, " (full)", " · full", 1), " (from ", " · from ", 1)
		what = strings.TrimSuffix(what, ")")
		if hand || !s.inRun {
			what += " → " + target
		}
		s.line(out, clock, "send", s.short(what))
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
		s.line(out, clock, "rsync", s.short(what))
	case strings.HasPrefix(rest, "ok, "):
		ok := strings.TrimPrefix(rest, "ok, ")
		ok = strings.Replace(ok, " autosnaps kept", " kept", 1)
		s.line(out, clock, "✓ ok", ok)
	case strings.HasPrefix(rest, "ERROR "):
		e := strings.TrimPrefix(rest, "ERROR ")
		if strings.HasPrefix(e, "-> ") {
			e = "→ " + strings.TrimPrefix(e, "-> ")
		}
		s.line(out, clock, "✗ ERROR", s.short(e))
	case strings.HasPrefix(rest, "sent "):
		s.line(out, clock, "✓ sent", s.short(strings.TrimPrefix(rest, "sent ")))
	case strings.HasPrefix(rest, "restored "):
		_, dest, _ := strings.Cut(rest, " to ")
		s.line(out, clock, "✓ done", "→ "+dest)
	case strings.HasPrefix(rest, "restore "):
		s.line(out, clock, "restore", s.short(strings.Replace(strings.TrimPrefix(rest, "restore "), " -> ", " → ", 1)))
	default:
		s.line(out, clock, "", s.short(rest))
	}
}
