package config

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/device"
	"go.yaml.in/yaml/v3"
)

// Fingerprint is a digest of the configuration the installation was read from
// and of every device-profile file it names, taken with every credential value
// blanked, so a change to any other byte of content changes it and nothing in
// it derives from a credential (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH,
// DEC-STATE-HOLDS-NO-CREDENTIALS). It is empty for an installation not read
// from a file's bytes.
func (in *Installation) Fingerprint() string { return in.fingerprint }

// fingerprintOf is the digest of the configuration bytes b, with each load's
// password blanked, and of the profile files' bytes by profile name. Where b
// cannot be read as a document it gives "", never a digest of bytes that may
// hold a credential.
func fingerprintOf(b []byte, profiles map[string][]byte) string {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return ""
	}
	blankCredentials(&doc)
	clean, err := yaml.Marshal(&doc)
	if err != nil {
		return ""
	}
	h := sha256.New()
	h.Write(clean)
	names := make([]string, 0, len(profiles))
	for n := range profiles {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		sum := sha256.Sum256(profiles[n])
		h.Write([]byte("\x00profile\x00" + n + "\x00"))
		h.Write(sum[:])
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// blankCredentials empties the value of every load's password in the document.
func blankCredentials(n *yaml.Node) {
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		blankCredentials(n.Content[0])
		return
	}
	if n.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != "loads" || n.Content[i+1].Kind != yaml.SequenceNode {
			continue
		}
		for _, l := range n.Content[i+1].Content {
			for j := 0; l.Kind == yaml.MappingNode && j+1 < len(l.Content); j += 2 {
				if l.Content[j].Value == "password" {
					l.Content[j+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: ""}
				}
			}
		}
	}
}

// CommandCeiling is the most load i can be commanded, in the unit it is
// commanded in, before it is rounded down to a whole step: its device type's
// maximum within its own hard limit and the site's, a load known only in watts
// counted at the lowest plausible voltage.
func (in *Installation) CommandCeiling(i int) float64 {
	l := in.loads[i]
	limitA := min(l.HardLimitA, in.site.HardLimitA)
	if l.Declaration.Unit == device.Watts {
		return min(l.Declaration.Max, limitA*l.Variant.MinV)
	}
	return min(l.Declaration.Max, limitA)
}

// maxSetBy is which of the three maxima of load i gives its command ceiling
// ([Installation.CommandCeiling]) its lowest whole step: its own hard limit,
// the site's or its device type's, named in that order on a tie
// (REQ-LIMITED-FORCED-RUN-002.C1).
func (in *Installation) maxSetBy(i int) core.MaxSource {
	l := in.loads[i]
	loadA, siteA, step := l.HardLimitA, in.site.HardLimitA, l.StepA
	if l.Declaration.Unit == device.Watts {
		loadA, siteA, step = loadA*l.Variant.MinV, siteA*l.Variant.MinV, l.Resolution
	}
	level := stepDown(in.CommandCeiling(i), step)
	switch {
	case stepDown(loadA, step) <= level:
		return core.MaxByLoadLimit
	case stepDown(siteA, step) <= level:
		return core.MaxBySiteLimit
	}
	return core.MaxByDevice
}

// FloorAboveHardLimit reports whether a floor or on draw of x, in the load's
// command unit, is more current than the load's hard limit allows.
func (l Load) FloorAboveHardLimit(x float64) bool { return l.floorAboveHardLimit(x) }
