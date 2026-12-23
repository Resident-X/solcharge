package loop_test

import (
	"fmt"
	"testing"
	"time"
)

// The words a withdrawal is previewed with, through the program: each says what
// the next decision would do, and the same withdrawal sent for real then leaves
// the load serving the demand named.

// chargeThenSoon is a surplus-only demand ranked above a deadline demand.
func chargeThenSoon(target, deadline string) string {
	return `  demands:
    - name: charge
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
    - name: soon
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: ` + target + `
      deadline: "` + deadline + `"
`
}

const oneKWhDemand = `  demands:
    - name: charge
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      target_kwh: 1
`

// hold sends each command for real.
func (p *requestProgram) hold(commands ...string) {
	p.t.Helper()
	for _, c := range commands {
		p.n++
		if a := p.send(carTopic+"command", fmt.Sprintf("h-%d", p.n), c); a["accepted"] != true {
			p.t.Fatalf("%s was answered %v", c, a)
		}
	}
}

// deliver has the car's register read wh and a decision made on it.
func (p *requestProgram) deliver(wh float64) {
	registerAt(p.r, wh)
	p.r.clock.Advance(10 * time.Second)
	p.view()
}

// previewsWithdrawal previews the withdrawal and checks its exact words and
// expected after-state, and that it changed nothing.
func (p *requestProgram) previewsWithdrawal(request, words, after string) {
	p.t.Helper()
	before := p.state()
	a := p.send(carTopic+"command", "w-"+request, `{"command":"withdraw","request":"`+request+`","preview":true}`)
	exp, _ := a["expected"].(map[string]any)
	if want := words + " " + after; a["accepted"] != true || a["words"] != want {
		p.t.Errorf("the preview says %q, want %q", a["words"], want)
	}
	if exp["outcome"] != "withdrawn" || exp["after"] != after {
		p.t.Errorf("the preview expects %v, want withdrawn with after %q", exp, after)
	}
	for _, d := range differences(before, p.state()) {
		p.t.Errorf("a preview changed %s", d)
	}
}

// withdrawsAndServes sends the withdrawal for real and checks the demand the
// next decision serves, empty for none.
func (p *requestProgram) withdrawsAndServes(request, demand string) {
	p.t.Helper()
	p.hold(`{"command":"withdraw","request":"` + request + `"}`)
	p.view()
	if got := p.views.last().Loads[0].Progress.Demand; got != demand {
		p.t.Errorf("after the withdrawal the load serves %q, want %q", got, demand)
	}
}

func openProgram(t *testing.T, policy string) *requestProgram {
	t.Helper()
	// The clock reads in the site's zone, as a host at the site does, so a
	// request's end is worded in site time.
	zone, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	p := startProgram(t, t0.In(zone), policy, false)
	registerAt(p.r, 0)
	p.r.clock.Advance(10 * time.Second)
	p.view()
	return p
}

const (
	run30      = `{"command":"forced_run","power_w":3000,"minutes":600}`
	withRun    = "Withdraws the forced run."
	withTarget = "Withdraws the target."
	stays      = "A one-off target of 2 kWh stays in force."
	reached    = "A one-off target of 2 kWh has been reached."
)

func governs(name string) string { return `The standing demand "` + name + `" then governs the load.` }

// OBL-USABILITY-001.C3: a one-off target that remains with no standing demand
// covering is served as the load's own demand, so it is said to stay in force
// and the load is not said to be off. From the energy that reaches it, it is
// said to have been reached and the load off; one watt-hour short it is not.
func TestWithdrawingARunSaysWhetherTheRemainingTargetIsServedOrReached(t *testing.T) {
	for name, policy := range map[string]string{"no standing demand": "", "none covers": tuesdayOnly} {
		for _, c := range []struct {
			wh            float64
			after, serves string
		}{
			{1999, stays, "one-off target"},
			{2000, reached + " The load is off.", ""},
		} {
			t.Run(fmt.Sprintf("%s at %v Wh", name, c.wh), func(t *testing.T) {
				p := openProgram(t, policy)
				p.deliver(c.wh) // before any request, so the load has drawn nothing else
				p.hold(`{"command":"target","kwh":2}`, run30)
				p.previewsWithdrawal("forced_run", withRun, c.after)
				p.withdrawsAndServes("forced_run", c.serves)
			})
		}
	}
}

// OBL-USABILITY-001.C3, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a remaining
// target is said beside the demand that governs: that it stays in force while
// short, and that it has been reached once it is, a scheduled forced run then
// governing.
func TestWithdrawingARunSaysTheRemainingTargetBesideTheDemandThatGoverns(t *testing.T) {
	p := openProgram(t, oneKWhDemand)
	p.hold(`{"command":"target","kwh":2}`, run30)
	p.previewsWithdrawal("forced_run", withRun, stays+" "+governs("charge"))
	p.withdrawsAndServes("forced_run", "charge")

	p = openProgram(t, freePower)
	p.hold(`{"command":"target","kwh":2}`, run30)
	p.r.clock.Advance(31 * time.Minute) // 11:31, inside the scheduled run
	p.deliver(2000)
	p.previewsWithdrawal("forced_run", withRun, reached+" "+governs("free power"))
}

// OBL-USABILITY-001.C3: a forced run that remains goes on, and nothing is said
// of standing demands, whether one covers or none does.
func TestWithdrawingATargetSaysOnlyThatTheForcedRunGoesOn(t *testing.T) {
	for name, policy := range map[string]string{"a demand covers": oneKWhDemand, "none covers": tuesdayOnly, "no standing demand": ""} {
		t.Run(name, func(t *testing.T) {
			p := openProgram(t, policy)
			p.hold(`{"command":"target","kwh":2}`, `{"command":"forced_run","power_w":3000,"minutes":30}`)
			p.previewsWithdrawal("target", withTarget, "The forced run at 3 kW goes on until 11:30 today or the session ends.")
		})
	}
}

// OBL-USABILITY-001.C3: standing demands that cover now and have all reached
// their targets are said to be reached, not absent. One watt-hour short, the
// demand still governs.
func TestWithdrawingARunSaysCoveringDemandsAreAllReached(t *testing.T) {
	for _, c := range []struct {
		wh            float64
		after, serves string
	}{
		{999, governs("charge"), "charge"},
		{1000, "Every standing demand in its window has reached its target or bound. The load is off.", ""},
	} {
		p := openProgram(t, oneKWhDemand)
		p.deliver(c.wh)
		p.hold(run30)
		p.previewsWithdrawal("forced_run", withRun, c.after)
		p.withdrawsAndServes("forced_run", c.serves)
	}
}

// OBL-USABILITY-001.C3, DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST: a lower-ranked
// demand that is urgent is the one named. The deadline demand's 1.38 kWh is an
// hour at the predicted 1380 W and the margin 15 minutes, so for 13:00 local its
// latest start is 11:45: a second before, neither is urgent and the
// higher-ranked demand is named.
func TestWithdrawingAStopNamesAnUrgentLowerRankedDemandFromItsLatestStart(t *testing.T) {
	latest := t0.Add(45 * time.Minute)
	for _, c := range []struct {
		at     time.Time
		serves string
	}{
		{latest.Add(-time.Second), "charge"},
		{latest, "soon"},
	} {
		p := openProgram(t, chargeThenSoon("1.38", "13:00"))
		p.hold(`{"command":"stop"}`)
		p.r.clock.Advance(c.at.Sub(p.r.clock.Now()))
		p.previewsWithdrawal("stop", "Withdraws the stop.", governs(c.serves))
		p.withdrawsAndServes("stop", c.serves)
	}
}

// OBL-USABILITY-001.C3, DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST: once a one-off
// target with a deadline is reached, the deadline demand's record for this
// window is finished, so withdrawing the target does not make it urgent again,
// though its own target is still short past its latest start. While the
// one-off target is short, by as little as a watt-hour, the record is open and
// the demand is named.
func TestWithdrawingAReachedDeadlineTargetDoesNotMakeItsFinishedDemandUrgent(t *testing.T) {
	// The load draws on after the register is read, and the target counts
	// that energy too.
	const drawnSince = 11.5
	for _, c := range []struct {
		delivered float64
		serves    string
	}{
		{1999, "soon"},
		{2000, "charge"},
	} {
		p := openProgram(t, chargeThenSoon("8", "13:00"))
		p.hold(fmt.Sprintf(`{"command":"target","kwh":2,"by":%q}`, t0.Add(3*time.Hour).Format(time.RFC3339)))
		p.deliver(c.delivered - drawnSince)
		if got := p.views.last().Loads[0].Progress; c.delivered < 2000 && got.DeliveredWh != c.delivered {
			t.Fatalf("delivered %v Wh toward the target, want %v", got.DeliveredWh, c.delivered)
		}
		p.previewsWithdrawal("target", withTarget, governs(c.serves))
		p.withdrawsAndServes("target", c.serves)
	}
}
