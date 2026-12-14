package autosnap

import (
	"bytes"
	"io"
	"strings"
	"sync"
)

// sectionWriter lays the log out in blocks: a header per run, a
// sub-header per subvolume / dataset, then that job's lines (time only,
// job name dropped). It takes lines as the log package writes them:
// "2006/01/02 15:04:05 message".
//
//	═══ 2026-12-14 15:36:51 · run start: 1 of 1 jobs enabled
//	  ── btrfs:/mnt/disks/recon/test
//	     15:36:51  take autosnap_2026-12-14_15-36-51_frequent
//	═══ 15:36:53 · run done in 2.051s: 1 ok, 0 failed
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

func (s *sectionWriter) format(out *bytes.Buffer, line string) {
	f := strings.SplitN(line, " ", 3)
	if len(f) < 3 || len(f[0]) != 10 || len(f[1]) != 8 {
		out.WriteString(line + "\n")
		return
	}
	date, clock, msg := strings.ReplaceAll(f[0], "/", "-"), f[1], f[2]
	switch {
	case strings.HasPrefix(msg, "run start"):
		out.WriteString("\n═══ " + date + " " + clock + " · " + msg + "\n")
		s.inRun, s.job = true, ""
		return
	case strings.HasPrefix(msg, "run done"):
		out.WriteString("═══ " + clock + " · " + msg + "\n")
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
	if job != s.job {
		if s.inRun {
			out.WriteString("  ── " + job + "\n")
		} else {
			// By hand (send / restore), outside a run.
			out.WriteString("\n─── " + date + " " + clock + " · " + job + "\n")
		}
		s.job = job
	}
	out.WriteString("     " + clock + "  " + rest + "\n")
}
