package main

import (
	"strings"
	"testing"
)

// REQ-COMMISSIONING-VALIDITY-001.C2: a kept pass for a load whose device type
// has since changed (here another profile, of the very same content) does not
// cover it: the control mode holds the load and says why. With the type
// unchanged the same run controls it.
func TestAChangedDeviceTypeWithdrawsAKeptPass(t *testing.T) {
	slow(t)
	const changed = "its device type changed since it was commissioned"
	for _, c := range []struct {
		name string
		to   string // the profile ha selects at run time
	}{{"the type unchanged", "ctl"}, {"the type changed", "ctl3"}} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			// ha is last in priority, so holding it holds back no other load.
			s := ctlSite(t, dir, "hc", "hb", "ha")
			s.config = strings.Replace(s.config, "  ctl2: ctl2.yaml\n", "  ctl2: ctl2.yaml\n  ctl3: ctl3.yaml\n", 1)
			s.files["ctl3.yaml"] = ctlProfile
			passesFor(t, s, passIdentities())
			head, ha, ok := strings.Cut(s.config, "name: ha\n")
			if !ok || !strings.Contains(ha, "profile: ctl\n") {
				t.Fatalf("the site has no load ha selecting ctl:\n%s", s.config)
			}
			s.config = head + "name: ha\n" + strings.Replace(ha, "profile: ctl\n", "profile: "+c.to+"\n", 1)
			r := runControl(t, s, ctlOpts{})
			for _, n := range []string{"hc", "hb"} {
				if !r.started(n) {
					t.Fatalf("load %s was not started:\n%s", n, r.log.String())
				}
			}
			if c.to == "ctl" {
				if !r.started("ha") {
					t.Errorf("with its type unchanged, ha was not started:\n%s", r.log.String())
				}
			} else if !r.uncovered("ha", changed) {
				t.Errorf("ha was not held for its changed device type:\n%s", r.log.String())
			}
		})
	}
}
