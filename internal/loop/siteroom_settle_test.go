package loop_test

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// conditions is what the two loads and the site are under, car first.
type conditions struct {
	plugged [2]bool
	stopped [2]bool
	forcedW [2]float64
	solar   float64
	house   float64
}

var settleLoads = [2]string{"car", "van"}

// settleRun is one pair driven by events, the commands checked against the
// hard limit after every decision.
type settleRun struct {
	t      *testing.T
	p      *pair
	limitW float64
	cmdW   [2]float64
	seen   [2]int
	over   bool
}

func newSettleRun(t *testing.T, inst *config.Installation, passes load.Passes, limitW float64, c conditions) *settleRun {
	r := &settleRun{t: t, p: newPairPassing(t, t0, inst, passes), limitW: limitW}
	r.p.site.SetHouse(simsite.Constant(c.house))
	r.p.site.SetSolar(simsite.Constant(c.solar))
	for i, m := range r.mems() {
		m.Set(func(rep *load.Report) { rep.Available = c.plugged[i] })
	}
	r.p.loop.Start()
	for i := range settleLoads {
		r.ask(i, c)
	}
	return r
}

func (r *settleRun) mems() [2]*loadtest.Memory { return [2]*loadtest.Memory{r.p.car, r.p.van} }

// ask makes load i's one-off requests those of c.
func (r *settleRun) ask(i int, c conditions) {
	name := settleLoads[i]
	for _, k := range []request.Kind{request.Stop, request.Forced} {
		if err := r.p.loop.Withdraw(name, k); err != nil {
			r.t.Fatal(err)
		}
	}
	q := request.Request{Kind: request.Forced, W: c.forcedW[i], For: 24 * time.Hour}
	if c.stopped[i] {
		q = request.Request{Kind: request.Stop}
	}
	if c.plugged[i] && (c.stopped[i] || c.forcedW[i] > 0) {
		if err := r.p.loop.Request(name, q); err != nil {
			r.t.Fatal(err)
		}
	}
	r.check()
}

func (r *settleRun) check() {
	for i, m := range r.mems() {
		for _, x := range m.SentSince(r.seen[i]) {
			r.cmdW[i] = x.Command().W
			r.seen[i]++
		}
	}
	if sum := r.cmdW[0] + r.cmdW[1]; r.limitW > 0 && sum > r.limitW+0.5 && !r.over {
		r.over = true
		r.t.Errorf("at %v the loads are commanded %v W and %v W, above the hard limit of %v W",
			r.p.clock.Now(), r.cmdW[0], r.cmdW[1], r.limitW)
	}
}

func (r *settleRun) advance(d time.Duration) {
	stop := r.p.site.Meter(10*time.Second, func(site.Reading) { r.p.loop.Measured(); r.check() })
	r.p.clock.Advance(d)
	stop()
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME, REQ-SURPLUS-PASSES-ON-001.C2:
// after any sequence of demands starting and ending, forced runs, stops and
// surplus and house load changes, held steady, the two loads settle as they do
// started in those conditions, and are never commanded above the hard limit,
// also with a load uncommissioned or stopping by itself until it waits for or
// is out of restarts. The seeds are fixed.
func TestTheSettledLevelsAreThoseOfAFreshStart(t *testing.T) {
	t.Parallel()
	// The first ten, and three whose events leave a holder entitled to less
	// than its floor.
	seeds := []uint64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 45, 50, 69}
	for _, kind := range []string{"hard limit", "import cap", "van uncommissioned", "van stops by itself"} {
		for _, seed := range seeds {
			t.Run(kind+" "+strconv.FormatUint(seed, 10), func(t *testing.T) {
				t.Parallel()
				settleCase(t, kind, rand.New(rand.NewPCG(seed, 1)))
			})
		}
	}
}

func settleCase(t *testing.T, kind string, rng *rand.Rand) {
	pick := func(v ...float64) float64 { return v[rng.IntN(len(v))] }
	var limitW float64
	var text string
	demands := daytime("car solar", "car") + daytime("van solar", "van")
	if kind == "import cap" {
		text = limited(0, pick(3000, 4600, 5500, 8000))
		demands = daytime("car solar", "car") + "      minimum_power_w: 2300\n" +
			daytime("van solar", "van") + "      minimum_power_w: 2300\n"
	} else {
		limitW = pick(3000, 4830, 4928, 5500, 5750, 6900)
		text = limited(limitW/230, 0)
	}
	inst, rep := config.Parse([]byte(text+van+"standing_policy:\n  demands:\n"+demands+"  priority:\n"+twoSolar), device.Compiled())
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	passes := load.Passes{"car": true, "van": kind != "van uncommissioned"}

	c := conditions{plugged: [2]bool{rng.IntN(2) == 0, rng.IntN(2) == 0}, solar: pick(0, 12000, 12000), house: 500}
	r := newSettleRun(t, inst, passes, limitW, c)
	var log []string
	for range 4 {
		i := rng.IntN(2)
		e := rng.IntN(7)
		if e >= 1 && e <= 3 && !c.plugged[i] {
			e = 6 // a request is made of a load that is there
		}
		switch e {
		case 0: // a demand starts or ends
			c.plugged[i] = !c.plugged[i] || rng.IntN(2) == 0
			c.stopped[i], c.forcedW[i] = false, 0
			r.ask(i, c)
			r.mems()[i].Set(func(rep *load.Report) { rep.Available = c.plugged[i] })
		case 1: // a forced run starts
			c.stopped[i], c.forcedW[i] = false, pick(2300, 3450, 4600)
			r.ask(i, c)
		case 2: // a stop
			c.stopped[i], c.forcedW[i] = true, 0
			r.ask(i, c)
		case 3: // a forced run or stop ends
			c.stopped[i], c.forcedW[i] = false, 0
			r.ask(i, c)
		case 4:
			c.solar = pick(0, 12000, 12000)
			r.p.site.SetSolar(simsite.Constant(c.solar))
		case 5:
			c.house = pick(500, 2500)
			r.p.site.SetHouse(simsite.Constant(c.house))
		case 6:
			c.plugged[i] = true
			r.mems()[i].Set(func(rep *load.Report) { rep.Available = true })
		}
		if kind == "van stops by itself" {
			r.p.van.Set(func(rep *load.Report) { rep.Draw.Value, rep.RunState = 0, protect.Stopped })
		}
		d := time.Duration(1+rng.IntN(5)) * time.Minute
		r.advance(d)
		log = append(log, fmt.Sprintf("%+v for %v", c, d))
	}
	r.advance(12 * time.Minute)
	r.p.loop.Stop()
	if kind == "van stops by itself" {
		return // the restarts spent are history a fresh start does not have
	}
	fresh := newSettleRun(t, inst, passes, limitW, c)
	fresh.advance(12 * time.Minute)
	fresh.p.loop.Stop()
	// A forced run asked for while another load holds the room lowers no
	// guaranteed draw or forced run,
	// so it may settle below what it has when asked for first.
	for i := range settleLoads {
		if c.forcedW[i] > 0 && r.cmdW[i] < fresh.cmdW[i] {
			return
		}
	}
	if r.cmdW != fresh.cmdW {
		t.Errorf("settled at %v W, a fresh start at %v W; limit %v W, after:\n%s", r.cmdW, fresh.cmdW, limitW, strings.Join(log, "\n"))
	}
}
