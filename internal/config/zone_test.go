package config

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/calendar"
)

// REQ-LOCAL-TIME-001: the site's local time zone is a required item naming a
// zone of the standard zone database, with no default; a missing or unknown
// zone is refused with the item named. An accepted one is the zone local days
// are reckoned in.
func TestZoneRequired(t *testing.T) {
	refused(t, edit(t, "  zone: Europe/London\n", ""), [2]string{"site.zone", "no default"})
	for _, bad := range []string{"Mars/Olympus_Mons", "Local", "BST"} {
		refused(t, edit(t, "  zone: Europe/London\n", "  zone: "+bad+"\n"), [2]string{"site.zone", "not a time zone"})
	}
	refused(t, edit(t, "  zone: Europe/London\n", "  zone: 3\n"), [2]string{"site.zone", "piece of text"})
	in := accepted(t, validFile)
	start, end := calendar.Day(in.Site().Zone, time.Date(2026, 3, 29, 12, 0, 0, 0, time.UTC))
	if end.Sub(start) != 23*time.Hour {
		t.Errorf("the day clocks go forward in the configured zone lasts %s", end.Sub(start))
	}
}

// DEC-SUPPORTED-PLATFORMS: the zone database is carried inside the artefact,
// so a host with none still reads a site's zone: the package that resolves
// zones embeds it.
func TestZoneDataEmbedded(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	embedded := false
	for _, f := range files {
		if filepath.Ext(f) != ".go" || len(f) > 8 && f[len(f)-8:] == "_test.go" {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range af.Imports {
			if p, _ := strconv.Unquote(im.Path.Value); p == "time/tzdata" {
				embedded = true
			}
		}
	}
	if !embedded {
		t.Error("no file of the configuration package imports time/tzdata: a host with no zone database could not read the zone")
	}
}
