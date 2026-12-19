package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// REQ-SELF-CONTAINED-ARTEFACT-001.C2: the release check fails when the built
// release lacks the card or carries one that differs from the repository's
// copy, and passes when the release's card is the repository's copy.
func TestReleaseCheckRefusesAMissingOrAlteredCard(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "solcharge-card.js")
	card := []byte("customElements.define(\"solcharge-card\", class {});\n")
	if err := os.WriteFile(repo, card, 0o644); err != nil {
		t.Fatal(err)
	}
	release := func(name string, content []byte) string {
		r := filepath.Join(dir, name)
		if err := os.MkdirAll(r, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r, "solcharge"), []byte("binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		if content != nil {
			if err := os.WriteFile(filepath.Join(r, "solcharge-card.js"), content, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return r
	}
	altered := append(bytes.Clone(card[:len(card)-1]), ' ', '\n') // one byte more, same start
	for _, c := range []struct {
		name    string
		release string
		code    int
		says    string
	}{
		{"no card", release("missing", nil), 1, "has no card"},
		{"altered card", release("altered", altered), 1, "differs from the repository's copy"},
		{"empty card", release("empty", []byte{}), 1, "differs from the repository's copy"},
		{"the repository's copy", release("good", card), 0, "is the repository's copy"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := run([]string{"release-card", "-release", c.release, "-card", repo}, &out, &errb)
			if code != c.code {
				t.Fatalf("exit %d, want %d (stderr %q)", code, c.code, errb.String())
			}
			if !strings.Contains(out.String()+errb.String(), c.says) {
				t.Errorf("output %q %q does not say %q", out.String(), errb.String(), c.says)
			}
		})
	}
	var out, errb bytes.Buffer
	if code := run([]string{"release-card", "-release", dir}, &out, &errb); code != 2 {
		t.Errorf("a missing -card flag ran the check (exit %d)", code)
	}
}
