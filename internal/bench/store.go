package bench

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

// stored is the score file: one entry per scenario holding its identifier,
// the generator's digest, the conditions the scores were taken under and every
// score.
type stored struct {
	Scenarios []storedRow `json:"scenarios"`
}

type storedRow struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
	// The conditions the scores were taken under.
	WindowFromS float64            `json:"window_from_s"`
	WindowToS   float64            `json:"window_to_s"`
	ImportValue float64            `json:"import_value"`
	ExportValue float64            `json:"export_value"`
	Scores      map[string]float64 `json:"scores"`
}

// Encode is the score file of rows.
func Encode(rows []Row) ([]byte, error) {
	var s stored
	for _, r := range rows {
		s.Scenarios = append(s.Scenarios, storedRow{r.ID, r.Digest, r.Cond.FromS, r.Cond.ToS, r.Cond.ImportValue, r.Cond.ExportValue, r.Scores})
	}
	return json.MarshalIndent(s, "", "  ")
}

// Decode reads a score file strictly: an unknown key, a score missing from a
// scenario or one the benchmark does not know is an error.
func Decode(b []byte) ([]Row, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var s stored
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("score file: %w", err)
	}
	var rows []Row
	seen := map[string]bool{}
	for _, e := range s.Scenarios {
		if e.ID == "" || e.Digest == "" {
			return nil, fmt.Errorf("score file: a scenario lacks its id or digest")
		}
		if seen[e.ID] {
			return nil, fmt.Errorf("score file: scenario %s is listed more than once", e.ID)
		}
		seen[e.ID] = true
		if !(e.ImportValue > 0) || !(e.ExportValue > 0) || !(e.WindowToS > e.WindowFromS) {
			return nil, fmt.Errorf("score file: scenario %s lacks its window or reference values", e.ID)
		}
		if len(e.Scores) != len(Names()) {
			return nil, fmt.Errorf("score file: scenario %s holds %d scores, want %d", e.ID, len(e.Scores), len(Names()))
		}
		for _, n := range Names() {
			if _, ok := e.Scores[n]; !ok {
				return nil, fmt.Errorf("score file: scenario %s lacks score %s", e.ID, n)
			}
		}
		rows = append(rows, Row{e.ID, e.Digest, Conditions{e.WindowFromS, e.WindowToS, e.ImportValue, e.ExportValue}, e.Scores})
	}
	return rows, nil
}

// ReadConfig reads a configuration file over the defaults, strictly.
func ReadConfig(path string) (Config, error) {
	c := DefaultConfig()
	if path == "" {
		return c, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	var in struct {
		ImportValue *float64           `json:"import_value"`
		ExportValue *float64           `json:"export_value"`
		Tolerance   map[string]float64 `json:"tolerance"`
		RatioMin    *float64           `json:"ratio_min"`
		RatioMax    *float64           `json:"ratio_max"`
		RatioStep   *float64           `json:"ratio_step"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return c, fmt.Errorf("benchmark configuration %s: %w", path, err)
	}
	for p, v := range map[*float64]*float64{&c.ImportValue: in.ImportValue, &c.ExportValue: in.ExportValue,
		&c.RatioMin: in.RatioMin, &c.RatioMax: in.RatioMax, &c.RatioStep: in.RatioStep} {
		if v != nil {
			*p = *v
		}
	}
	for n, t := range in.Tolerance {
		c.Tolerance[n] = t
	}
	return c, c.Validate()
}

// Play runs each scenario over the window under the tuning values and scores
// it from its ledger.
func Play(ids []string, from, to time.Duration, tuning map[string]string, c Config) ([]Row, error) {
	var rows []Row
	for _, id := range ids {
		sc, err := scenario.Generate(id)
		if err != nil {
			return nil, err
		}
		res, err := scenariorun.RunWindowTuned(sc, from, to, tuning)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", id, err)
		}
		r := FromLedger(sc.ID(), sc.Digest(), res.Ledger, c)
		r.Cond.FromS, r.Cond.ToS = from.Seconds(), to.Seconds()
		rows = append(rows, r)
	}
	return rows, nil
}
