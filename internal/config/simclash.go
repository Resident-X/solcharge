package config

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Resident-X/solcharge/internal/device"
)

// SimulationClashes are the ways a simulation run on this installation would
// use the same source or destination as a real measurement or real device of
// it, one sentence each, none when it would not
// (REQ-LIVE-SIMULATION-001.C2). It judges structure alone, never meaning: a
// topic the run publishes to (the home-automation tree, its command topics
// included, and the discovery prefix) that equals or wildcard-matches a
// measurement topic it reads; a simulated load carrying a broker draw binding,
// which would read a real device's draw; and the simulation's state directory
// being the site's. simStateDir is where the run keeps its simulated devices'
// state.
func (in *Installation) SimulationClashes(simStateDir string) []string {
	var out []string
	published := map[string]string{
		"the home-automation base topic": in.ha.BaseTopic,
		"the discovery prefix":           in.ha.DiscoveryPrefix,
	}
	reads := map[string]string{
		"the grid measurement":           in.site.Grid.Topic,
		"the solar measurement":          in.site.Solar.Topic,
		"the battery power measurement":  in.site.Battery.Topic,
		"the battery charge measurement": in.site.BatterySoC.Topic,
	}
	for _, l := range in.loads {
		if l.Draw.Topic != "" {
			reads["the draw of load "+l.Name] = l.Draw.Topic
		}
	}
	for what, topic := range reads {
		if topic == "" {
			continue
		}
		for pubWhat, prefix := range published {
			if under(topic, prefix) {
				out = append(out, fmt.Sprintf("the simulation would publish under %s %q, which covers %s %q it reads", pubWhat, prefix, what, topic))
			}
		}
	}
	for _, l := range in.loads {
		if l.Declaration.Protocol == device.OCPP16 && l.Draw.Topic != "" {
			out = append(out, fmt.Sprintf("simulated load %s has a broker draw binding on %q, which would read a real device's draw", l.Name, l.Draw.Topic))
		}
	}
	if simStateDir != "" && filepath.Clean(simStateDir) == filepath.Clean(in.stateDir) {
		out = append(out, fmt.Sprintf("the simulation's state would be kept in the site's own state directory %q", in.stateDir))
	}
	sort.Strings(out)
	return out
}

// under reports whether topic, which may carry MQTT wildcards, equals prefix or
// lies under it, or can match a topic that does.
func under(topic, prefix string) bool {
	t, p := strings.Split(topic, "/"), strings.Split(prefix, "/")
	for i, pl := range p {
		if i >= len(t) {
			return false
		}
		if t[i] == "#" {
			return true
		}
		if t[i] != "+" && t[i] != pl {
			return false
		}
	}
	return true
}
