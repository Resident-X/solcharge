package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// releaseCardName is the card's file name in the built release.
const releaseCardName = "solcharge-card.js"

// releaseCardCmd checks a built release directory: it fails when the release
// holds no card or holds one that differs from the repository's copy
// (REQ-SELF-CONTAINED-ARTEFACT-001.C2).
//
//	checks release-card -release <dir> -card <repository card>
func releaseCardCmd(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("release-card", flag.ContinueOnError)
	flags.SetOutput(stderr)
	release := flags.String("release", "", "the built release directory")
	card := flags.String("card", "", "the repository's copy of the card")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if err := noArgs(flags); err != nil {
		sayln(stderr, "checks release-card:", err)
		return 2
	}
	if err := required(flags, "release", "card"); err != nil {
		sayln(stderr, "checks release-card:", err)
		return 2
	}
	if err := CheckReleaseCard(*release, *card); err != nil {
		sayln(stderr, "checks release-card:", err)
		return 1
	}
	sayf(stdout, "the release's card is the repository's copy\n")
	return 0
}

// CheckReleaseCard fails when the release directory has no card, or its card
// differs byte for byte from the repository's copy.
func CheckReleaseCard(releaseDir, repoCard string) error {
	want, err := os.ReadFile(repoCard)
	if err != nil {
		return fmt.Errorf("the repository's card: %w", err)
	}
	got, err := os.ReadFile(filepath.Join(releaseDir, releaseCardName))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the release in %s has no card %s", releaseDir, releaseCardName)
	}
	if err != nil {
		return fmt.Errorf("the release's card: %w", err)
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("the release's card %s differs from the repository's copy %s", filepath.Join(releaseDir, releaseCardName), repoCard)
	}
	return nil
}
