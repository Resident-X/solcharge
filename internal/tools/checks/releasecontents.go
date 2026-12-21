package main

import (
	elffile "debug/elf"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/Resident-X/solcharge/internal/device"
)

// releaseBinary is a binary the release builds, for the platform it is
// deployed on.
type releaseBinary struct {
	file    string
	machine elffile.Machine
	name    string
}

// releaseBinaries are the binaries the release task builds: one static binary
// for the platform the system is deployed on (DEC-SUPPORTED-PLATFORMS).
var releaseBinaries = []releaseBinary{{file: "solcharge", machine: elffile.EM_X86_64, name: "linux/amd64"}}

// releaseSetupDoc is the setup documentation's name in the built release.
const releaseSetupDoc = "SETUP.md"

var exampleType = regexp.MustCompile(`(?m)^\s+type: ([a-z0-9-]+)\s*$`)

// releaseContentsCmd checks a built release directory for everything an
// installer needs, and names each item missing from it
// (REQ-SELF-CONTAINED-ARTEFACT-001.C2).
//
//	checks release-contents -release <dir> -card <repository card>
func releaseContentsCmd(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("release-contents", flag.ContinueOnError)
	flags.SetOutput(stderr)
	release := flags.String("release", "", "the built release directory")
	card := flags.String("card", "", "the repository's copy of the card")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if err := noArgs(flags); err != nil {
		sayln(stderr, "checks release-contents:", err)
		return 2
	}
	if err := required(flags, "release", "card"); err != nil {
		sayln(stderr, "checks release-contents:", err)
		return 2
	}
	if missing := CheckReleaseContents(*release, *card); len(missing) > 0 {
		for _, m := range missing {
			sayln(stderr, "checks release-contents:", m)
		}
		return 1
	}
	sayf(stdout, "the release holds the binary, the card, an example for each device type, the example device profile and the setup documentation\n")
	return 0
}

// CheckReleaseContents lists each item the built release lacks: the binary for
// each deployment platform the release builds, the home-automation card, an
// example configuration for each device type a compiled driver serves, the
// example device profile and the setup documentation.
func CheckReleaseContents(releaseDir, repoCard string) []string {
	var missing []string
	for _, b := range releaseBinaries {
		if why := binaryProblem(filepath.Join(releaseDir, b.file), b); why != "" {
			missing = append(missing, fmt.Sprintf("the release in %s has no usable %s binary %s: %s", releaseDir, b.name, b.file, why))
		}
	}
	if err := CheckReleaseCard(releaseDir, repoCard); err != nil {
		missing = append(missing, err.Error())
	}
	have := map[string]bool{}
	examples, _ := filepath.Glob(filepath.Join(releaseDir, "examples", "*.yaml"))
	for _, f := range examples {
		if b, err := os.ReadFile(f); err == nil {
			for _, m := range exampleType.FindAllStringSubmatch(string(b), -1) {
				have[m[1]] = true
			}
		}
	}
	var types []string
	for _, d := range device.Compiled().All() {
		types = append(types, d.Type)
	}
	sort.Strings(types)
	for _, t := range types {
		if !have[t] {
			missing = append(missing, fmt.Sprintf("the release in %s has no example configuration for the device type %s", releaseDir, t))
		}
	}
	if profiles, _ := filepath.Glob(filepath.Join(releaseDir, "examples", "profiles", "*.yaml")); len(profiles) == 0 {
		missing = append(missing, fmt.Sprintf("the release in %s has no example device profile in examples/profiles", releaseDir))
	}
	if st, err := os.Stat(filepath.Join(releaseDir, releaseSetupDoc)); err != nil || st.Size() == 0 {
		missing = append(missing, fmt.Sprintf("the release in %s has no setup documentation %s", releaseDir, releaseSetupDoc))
	}
	return missing
}

// binaryProblem is why the file is not the binary for the platform: absent,
// not an executable program, or built for another machine.
func binaryProblem(path string, b releaseBinary) string {
	if _, err := os.Stat(path); err != nil {
		return "it is missing"
	}
	f, err := elffile.Open(path)
	if err != nil {
		return "it is not an executable program"
	}
	defer func() { _ = f.Close() }()
	if f.Machine != b.machine {
		return fmt.Sprintf("it is built for %s", f.Machine)
	}
	return ""
}
