package bench

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/Resident-X/solcharge/internal/realdays"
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
// (DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES).
func Encode(rows []Row) ([]byte, error) {
	var s stored
	for _, r := range rows {
		s.Scenarios = append(s.Scenarios, storedRow{r.ID, r.Digest, r.Cond.FromS, r.Cond.ToS, r.Cond.ImportValue, r.Cond.ExportValue, r.Scores})
	}
	return json.MarshalIndent(s, "", "  ")
}

// Decode reads a score file strictly: an unknown key, a class score missing from a
// scenario or a score the benchmark does not know is an error; a row without
// the current per-binding scores is read and reported stale by [Compare].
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
		// the class scores are strict; per-binding scores may be missing or
		// from another binding set, which makes the row stale, not malformed
		for _, n := range Names() {
			if _, ok := e.Scores[n]; !ok {
				return nil, fmt.Errorf("score file: scenario %s lacks score %s", e.ID, n)
			}
		}
		for n := range e.Scores {
			if _, perBinding := ParentClass(n); !perBinding && !contains(Names(), n) && n != DeadlinesMet {
				return nil, fmt.Errorf("score file: scenario %s holds score %s, which the benchmark does not know", e.ID, n)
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
		ImportValue      *float64           `json:"import_value"`
		ExportValue      *float64           `json:"export_value"`
		Tolerance        map[string]float64 `json:"tolerance"`
		ReferenceSolarWh *float64           `json:"reference_solar_wh"`
		RatioMin         *float64           `json:"ratio_min"`
		RatioMax         *float64           `json:"ratio_max"`
		RatioStep        *float64           `json:"ratio_step"`
		ShareTolerance   *float64           `json:"share_tolerance"`
		PriorityS        *float64           `json:"priority_sustained_s"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return c, fmt.Errorf("benchmark configuration %s: %w", path, err)
	}
	for p, v := range map[*float64]*float64{&c.ImportValue: in.ImportValue, &c.ExportValue: in.ExportValue, &c.ReferenceSolarWh: in.ReferenceSolarWh,
		&c.RatioMin: in.RatioMin, &c.RatioMax: in.RatioMax, &c.RatioStep: in.RatioStep, &c.ShareTolerance: in.ShareTolerance} {
		if v != nil {
			*p = *v
		}
	}
	if in.PriorityS != nil {
		c.PrioritySustained = time.Duration(*in.PriorityS * float64(time.Second))
	}
	for n, t := range in.Tolerance {
		c.Tolerance[n] = t
	}
	return c, c.Validate()
}

// Play runs each scenario over the window under the tuning values and scores
// it from its ledger.
func Play(ids []string, from, to time.Duration, tuning map[string]string, c Config) ([]Row, error) {
	rows, _, err := PlayJudged(ids, from, to, tuning, c)
	return rows, err
}

// PlayJudged is [Play] that also judges each multi-load day it plays and
// returns its verdict beside the scores. A multi-load day with deadline
// demands carries the deadlines-met score.
func PlayJudged(ids []string, from, to time.Duration, tuning map[string]string, c Config) ([]Row, []MultiVerdict, error) {
	var rows []Row
	var verdicts []MultiVerdict
	for _, id := range ids {
		sc, err := scenario.Generate(id)
		if err != nil {
			return nil, nil, err
		}
		res, err := scenariorun.RunWindowTuned(sc, from, to, tuning)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", id, err)
		}
		r := FromLedger(sc.ID(), sc.Digest(), res.Ledger, c)
		r.Cond.FromS, r.Cond.ToS = from.Seconds(), to.Seconds()
		if res.Multi != nil {
			v := JudgeMulti(*res.Multi, c)
			verdicts = append(verdicts, v)
			if v.DeadlinesDue > 0 {
				r.Scores[DeadlinesMet] = float64(v.DeadlinesMet)
			}
		}
		rows = append(rows, r)
	}
	return rows, verdicts, nil
}

// RecordedPrefix starts the identifier of every recorded day's row, keeping
// recorded rows distinct from generated ones in any score file.
const RecordedPrefix = "recorded:"

// PlayRecorded runs each recorded day whole under the tuning values and
// scores it from its ledger. A row's identifier is the day's name under
// [RecordedPrefix], its digest a hash of the day's measurements, and its
// window the day's own length, so a stored row that no longer matches the day
// is stale.
func PlayRecorded(days []realdays.Day, tuning map[string]string, c Config) ([]Row, error) {
	var rows []Row
	for _, d := range days {
		ms := d.Measurements()
		res, err := scenariorun.RunRecordedTuned(ms, tuning)
		if err != nil {
			return nil, fmt.Errorf("recorded day %s: %w", d.Name, err)
		}
		r := FromLedger(RecordedPrefix+d.Name, digest(ms), res.Ledger, c)
		r.Cond.ToS = res.End.Sub(res.Start).Seconds()
		rows = append(rows, r)
	}
	return rows, nil
}

// digest hashes a day's measurements.
func digest(ms []realdays.Measurement) string {
	h := sha256.New()
	var b [8]byte
	put := func(v uint64) { binary.BigEndian.PutUint64(b[:], v); h.Write(b[:]) }
	for _, m := range ms {
		put(uint64(m.Received.UnixNano()))
		put(uint64(m.Source.UnixNano()))
		put(math.Float64bits(m.Value))
		h.Write([]byte(m.Role + "\x00" + m.Name + "\x00" + m.Origin + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
