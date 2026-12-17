package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/config"
)

const entries = `# top comment
loads:
  - name: a   # first
    type: x
    floor_a: 6 # keep me
    response_time: 10s
  - name: b
    type: x
    response_time: 10s
`

// REQ-COMMISSIONING-ADOPT-001.C1: only the changed values' lines are
// rewritten, or one key line added at the entry's indentation, and every other
// byte, comments included, is as it was; another load's identical key is
// untouched.
func TestRewriteLoadEntryChangesOnlyTheNamedValues(t *testing.T) {
	got, err := config.RewriteLoadEntry([]byte(entries), "a", []config.Edit{{Key: "response_time", Value: "20s"}, {Key: "floor_a", Value: "7"}, {Key: "step_a", Value: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.NewReplacer("floor_a: 6 #", "floor_a: 7 #", "response_time: 10s\n  - name: b", "response_time: 20s\n  - name: b").Replace(entries)
	want = strings.Replace(want, "    type: x\n    floor_a", "    type: x\n    floor_a", 1)
	want = strings.Replace(want, "  - name: a   # first\n", "  - name: a   # first\n    step_a: 1\n", 1)
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// An entry that is the last line of a file with no final newline.
	last := strings.TrimSuffix(entries, "\n")
	got, err = config.RewriteLoadEntry([]byte(last), "b", []config.Edit{{Key: "floor_a", Value: "7"}})
	if err != nil || string(got) != strings.Replace(last, "  - name: b\n", "  - name: b\n    floor_a: 7\n", 1) {
		t.Errorf("%v\n%s", err, got)
	}
}

// REQ-COMMISSIONING-ADOPT-001.C1: an entry in a form that cannot be rewritten
// that way, or one that does not exist, is refused naming why.
func TestRewriteLoadEntryRefusesWhatItCannotRewrite(t *testing.T) {
	for _, c := range []struct{ name, text, load, why string }{
		{"flow", "loads:\n  - {name: a, type: x}\n", "a", "flow style"},
		{"quoted", "loads:\n  - name: a\n    response_time: \"10s\"\n", "a", "plain one-line"},
		{"anchored value", "loads:\n  - name: a\n    response_time: &t 10s\n", "a", "plain one-line"},
		{"no such load", entries, "zzz", "no load zzz"},
		{"first item not one line", "loads:\n  - name: >\n      a\n    type: x\n", "a", ""},
	} {
		if _, err := config.RewriteLoadEntry([]byte(c.text), c.load, []config.Edit{{Key: "response_time", Value: "20s"}}); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// REQ-COMMISSIONING-ADOPT-001.C3: the raw digest sees every byte of the
// configuration and of a profile file it names, whether or not the file is
// valid, and matches the digest of the installation read from the same bytes.
func TestReadRawSeesEveryByteOfTheFilesItNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.yaml"), []byte("a: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "site.yaml")
	write := func(s string) {
		if err := os.WriteFile(cfg, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("profiles:\n  p: p.yaml\n")
	_, d1, err := config.ReadRaw(cfg)
	if err != nil {
		t.Fatal(err)
	}
	write("profiles:\n  p: p.yaml\n# c\n")
	_, d2, _ := config.ReadRaw(cfg)
	write("profiles:\n  p: p.yaml\n")
	if err := os.WriteFile(filepath.Join(dir, "p.yaml"), []byte("a: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, d3, _ := config.ReadRaw(cfg)
	_, d4, _ := config.ReadRaw(cfg)
	if d1 == d2 || d1 == d3 || d2 == d3 || d3 != d4 {
		t.Errorf("digests: %s %s %s %s", d1, d2, d3, d4)
	}
	write("profiles:\n  p: missing.yaml\n")
	if _, _, err := config.ReadRaw(cfg); err == nil {
		t.Error("an unreadable profile file gave a digest")
	}
}

// REQ-COMMISSIONING-ADOPT-001.C1: a file with CRLF line endings, and one whose
// last line has no newline, are rewritten for a value in place and for a key
// inserted, with every byte outside the changed lines as it was and the line
// endings kept.
func TestRewriteLoadEntryKeepsLineEndingsAndFinalLine(t *testing.T) {
	crlf := strings.ReplaceAll(entries, "\n", "\r\n")
	for _, c := range []struct{ name, text, nl string }{
		{"crlf", crlf, "\r\n"},
		{"no trailing newline", strings.TrimSuffix(entries, "\n"), "\n"},
		{"crlf no trailing newline", strings.TrimSuffix(crlf, "\r\n"), "\r\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := config.RewriteLoadEntry([]byte(c.text), "a", []config.Edit{{Key: "floor_a", Value: "7"}, {Key: "step_a", Value: "1"}})
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Replace(c.text, "floor_a: 6 #", "floor_a: 7 #", 1)
			want = strings.Replace(want, "  - name: a   # first"+c.nl, "  - name: a   # first"+c.nl+"    step_a: 1"+c.nl, 1)
			if string(got) != want {
				t.Errorf("in place and inserted:\ngot  %q\nwant %q", got, want)
			}
			// The entry that ends the file: a value in place and a key inserted.
			got, err = config.RewriteLoadEntry([]byte(c.text), "b", []config.Edit{{Key: "response_time", Value: "20s"}, {Key: "step_a", Value: "1"}})
			if err != nil {
				t.Fatal(err)
			}
			want = strings.Replace(c.text, "    response_time: 10s", "    response_time: 20s", 2)
			want = strings.Replace(want, "response_time: 20s"+c.nl+"  - name: b", "response_time: 10s"+c.nl+"  - name: b", 1)
			want = strings.Replace(want, "  - name: b"+c.nl, "  - name: b"+c.nl+"    step_a: 1"+c.nl, 1)
			if string(got) != want {
				t.Errorf("last entry:\ngot  %q\nwant %q", got, want)
			}
		})
	}
}
