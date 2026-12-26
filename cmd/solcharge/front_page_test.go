package main

import (
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// frontPageMaxImage is the most a picture on the front page may weigh.
const frontPageMaxImage = 5 << 20

var (
	mdLink  = regexp.MustCompile(`(!?)\[([^\]]*(?:\[[^\]]*\][^\]]*)*)\]\(([^)\s]+)\)`)
	htmlTag = regexp.MustCompile(`<(img|source)\b[^>]*>`)
	tagAttr = regexp.MustCompile(`(src|srcset|alt)="([^"]*)"`)
)

// frontPageProblems is what is wrong with the links and pictures of a page
// whose relative links start at dir: a link or picture that resolves to no
// file, a picture over max bytes and a picture with no text alternative.
func frontPageProblems(page, dir string, max int64) []string {
	var out []string
	target := func(ref string, picture bool) {
		if strings.Contains(ref, "://") || strings.HasPrefix(ref, "#") {
			return
		}
		path, _, _ := strings.Cut(ref, "#")
		st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(path)))
		switch {
		case err != nil:
			out = append(out, "does not resolve: "+ref)
		case picture && st.Size() > max:
			out = append(out, "too large: "+ref)
		}
	}
	for _, m := range mdLink.FindAllStringSubmatch(page, -1) {
		if m[1] == "!" && strings.TrimSpace(m[2]) == "" {
			out = append(out, "no text alternative: "+m[3])
		}
		target(m[3], m[1] == "!")
		// A picture inside a link's text is a picture too, such as a badge.
		if m[1] == "" {
			for _, in := range mdLink.FindAllStringSubmatch(m[2], -1) {
				if in[1] == "!" && strings.TrimSpace(in[2]) == "" {
					out = append(out, "no text alternative: "+in[3])
				}
				target(in[3], in[1] == "!")
			}
		}
	}
	for _, tag := range htmlTag.FindAllStringSubmatch(page, -1) {
		attr := map[string]string{}
		for _, a := range tagAttr.FindAllStringSubmatch(tag[0], -1) {
			attr[a[1]] = html.UnescapeString(a[2])
		}
		if tag[1] == "img" && strings.TrimSpace(attr["alt"]) == "" {
			out = append(out, "no text alternative: "+tag[0])
		}
		for _, k := range []string{"src", "srcset"} {
			if attr[k] != "" {
				target(attr[k], true)
			}
		}
	}
	return out
}

// REQ-PROJECT-INTRODUCTION-001.C1, REQ-PROJECT-INTRODUCTION-001.C3: every
// relative link of the front page resolves, so a reader reaches where it says to
// go next, and each picture is small enough to load and has a text alternative.
func TestFrontPageLinksAndPicturesAreSound(t *testing.T) {
	readme := readRepoFile(t, "README.md")
	for _, p := range frontPageProblems(readme, "../..", frontPageMaxImage) {
		t.Errorf("README.md: %s", p)
	}
	for _, s := range []string{"docs/images/card-light.png", "docs/images/card-dark.png", "docs/images/day.gif", "docs/DEVELOPMENT.md", "docs/SETUP.md"} {
		if !strings.Contains(readme, s) {
			t.Errorf("README.md does not show or link %s", s)
		}
	}
}

// REQ-PROJECT-INTRODUCTION-001.C3: the check of the front page refuses each
// fault it is there for, and takes a picture of exactly the most it may weigh.
func TestFrontPageCheckRefusesEachFault(t *testing.T) {
	dir := t.TempDir()
	for name, size := range map[string]int{"at.png": 10, "over.png": 11} {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		page string
		want string
	}{
		{`![a](at.png) [s](at.png#part) [w](https://example.com/x) [h](#top)`, ""},
		{`<img alt="a" src="at.png">`, ""},
		{`![a](over.png)`, "too large: over.png"},
		{`<source srcset="over.png">`, "too large: over.png"},
		{`[s](over.png)`, ""},
		{`[s](gone.md)`, "does not resolve: gone.md"},
		{`<img alt="a" src="gone.png">`, "does not resolve: gone.png"},
		{`![ ](at.png)`, "no text alternative: at.png"},
		{`<img src="at.png">`, `no text alternative: <img src="at.png">`},
		{`<img alt="" src="at.png">`, `no text alternative: <img alt="" src="at.png">`},
		{`[![b](gone.svg)](at.png)`, "does not resolve: gone.svg"},
	} {
		if got := strings.Join(frontPageProblems(c.page, dir, 10), "; "); got != c.want {
			t.Errorf("%s: got %q, want %q", c.page, got, c.want)
		}
	}
}
