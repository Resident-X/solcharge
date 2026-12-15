package config

import (
	"os"
	"path/filepath"
)

// Recording is the optional recording section: where a run writes the site's
// measurements and for how many days it keeps them (REQ-SITE-RECORDER-001.C1,
// REQ-LIVE-SIMULATION-001.C6).
type Recording struct {
	// Location is the absolute directory recordings are written under; empty
	// means nothing is recorded.
	Location string
	// RetentionDays is how many days a recorded day is kept; zero keeps every
	// day.
	RetentionDays int
}

var recordingKeys = []string{"location", "retention_days"}

// readRecording reads the optional recording section. A location must be
// absolute and must not lie inside a repository, so a recording of the site
// is never committed by accident (REQ-RECORDED-DATA-PRIVATE-001).
func readRecording(top *section) Recording {
	var rec Recording
	s := top.sub("recording", recordingKeys)
	if n := s.vals["location"]; n != nil {
		if loc, ok := s.text("location"); ok {
			switch {
			case !filepath.IsAbs(loc):
				s.r.add(n, join(s.path, "location"), "%q must be an absolute path", loc)
			default:
				loc = filepath.Clean(loc)
				if dir, in := insideRepository(loc); in {
					s.r.add(n, join(s.path, "location"), "%q lies inside a repository (%s holds a version-control entry); recordings of the site must be kept outside one", loc, dir)
				} else {
					rec.Location = loc
				}
			}
		}
	} else if s.has("retention_days") {
		s.r.add(s.vals["retention_days"], join(s.path, "retention_days"), "is set without a location; there is nothing to keep")
	}
	if n, ok := s.count("retention_days", false); ok {
		rec.RetentionDays = n
	}
	return rec
}

// insideRepository reports whether path, or the nearest existing directory
// above it, or any directory above that, after resolving links, holds a
// version-control entry (a .git directory or file), and which directory does.
func insideRepository(path string) (string, bool) {
	d := path
	for {
		if _, err := os.Stat(d); err == nil {
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", false
		}
		d = parent
	}
	if r, err := filepath.EvalSymlinks(d); err == nil {
		d = r
	}
	for {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d, true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", false
		}
		d = parent
	}
}
