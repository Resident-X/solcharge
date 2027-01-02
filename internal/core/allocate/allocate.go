// Package allocate is the cross-load allocator: the pure layer between the plan
// (each load's governing demand) and the per-kind controllers
// (DEC-LAYERED-PURE-DECISION-CORE). From the surplus the loads share and each
// load's demand it works out what each load may draw: guaranteed draw is fed
// from surplus first, spare surplus follows the standing policy's one ordered
// priority list and its weighted share groups, surplus a demand cannot take
// passes on, and a lower rank gives way to a higher one only once the surplus
// has persisted (DEC-GUARANTEED-DRAW-TAKES-SURPLUS-FIRST,
// DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME). It has no input or output
// and reads no clock: the pool, the loads and the time are passed in.
package allocate

import (
	"github.com/Resident-X/solcharge/internal/core/plain"
	"math"
	"sort"
	"strings"
	"time"
)

// Load is one controlled load as the allocator sees it at a decision.
type Load struct {
	Name string
	// Rank is the place in the priority list of the demand the load serves, 1
	// the highest; a load serving no listed demand ranks below every listed
	// one, in configuration order. Group names its share group, empty for
	// none, and Weight its share of the group's spare surplus, zero taken as
	// one.
	Rank   int
	Group  string
	Weight float64
	// Urgent is whether the demand the load serves is urgent: it takes surplus
	// ahead of every non-urgent demand on any load, and among urgent demands
	// by rank (DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST).
	Urgent bool
	// GuaranteedW is the load's guaranteed draw as the level it runs at
	// (DEF-GUARANTEED-DRAW), zero for none or below its floor.
	GuaranteedW float64
	// TakesSpare is whether its unmet demand permits surplus draw: it is
	// available, not idle or at its target, and not under a forced run, a stop
	// request or no demand.
	TakesSpare bool
	// FloorW, MaxW and StepW are its lowest running power, the most it may be
	// commanded to and the resolution it is commanded in.
	FloorW, MaxW, StepW float64
	// CmdW is the command in force and DrawW its fresh measured draw, zero
	// where none: the pool counts a load at what it draws, never at what it
	// was commanded (REQ-UNCOMMANDED-DRAW-001.C2).
	CmdW, DrawW float64
	// ReserveW, where above zero, is the most a running load is reserved in the
	// surplus shares: its command is capped for drawing less than it was
	// offered, so what it does not draw passes on to the next-ranked demand
	// (REQ-UNCOMMANDED-DRAW-001.C2, REQ-SURPLUS-PASSES-ON-001.C2). It bounds the
	// share only, not MaxW, the guaranteed draw or the hard-limit count.
	ReserveW float64
	// StartNeedW is the surplus the load's own start rule needs, beyond its
	// guaranteed draw, before it starts from off; zero where it has no start
	// rule of its own, and its floor is then what it is reserved. It is judged
	// by the load's own controller from the inputs its start test uses, never
	// restated here (OBL-OBJECTIVE-001.C5).
	StartNeedW float64
	// HeldBy, where not empty, says in plain words which device protection
	// holds the load as it is and until when: a load that is off cannot be
	// started, one that runs cannot be stopped.
	HeldBy string
	// CannotReduce is set for a load that cannot be lowered now (lost,
	// unavailable or faulted): a reduction never waits for it.
	CannotReduce bool
	// NotFollowing is set for a load that has not followed a reduction: it is
	// still asked, and nothing waits for it to give way.
	NotFollowing bool
	// Satisfied is set for a continuous load that reports itself satisfied: it
	// is offered its floor, never more, and takes none of the spare, which
	// passes to the next load in order. A load whose offer cannot be held at a
	// minimum (an on/off load) never sets it
	// (DEC-SATISFIED-LOAD-HOLDS-MINIMUM-OFFER-AND-PASSES-SPARE-DOWN).
	Satisfied bool
	// ClaimW is what the load claims of the room under the site's limits: the
	// highest level it could be commanded now were the limits to leave it all
	// the room, zero where it would be commanded nothing.
	ClaimW float64
	// OwnClaimW, where above ClaimW, is what this load's own grant is judged
	// with: the load takes ClaimW from the others and is itself given what it
	// would be given claiming this.
	OwnClaimW float64
	// unwaited is set where Allocate judges this load's own grant: no load
	// gives way to it, so it waits for none.
	unwaited bool
	// Forced is set for a load under a forced run.
	Forced bool
	// ForcedW is the level the forced run would be given were the other loads
	// to leave it all the room, zero where none would run.
	ForcedW float64
	// Protected is set for a running load a device protection forbids a stop.
	Protected bool
	// CountA is what the load is counted at against the site's hard limit, and
	// AmpsPerW the amps a watt of it draws; zero for a load that takes no
	// room.
	CountA, AmpsPerW float64
}

// holdsFloor is whether the load is satisfied and offered power: its grant is
// its floor, which is not counted against the spare the next load is passed,
// as the load is not drawing it.
func (l Load) holdsFloor() bool { return l.Satisfied && l.CmdW > 0 }

// starting is whether the load is off, takes surplus and is judged to start on
// the surplus its own start rule needs, StartNeedW, which the guaranteed draw
// does not cover.
func (l Load) starting() bool {
	return !l.running() && l.StartNeedW > 0 && l.GuaranteedW < l.FloorW
}

// wouldStart is whether the surplus left, rem, would start the load were no
// protection holding it: its own start need, which holds the export margin
// already, else its floor less the guaranteed draw, which the margin is left
// out of (JRN-REVIEW-ENERGY-001.C1).
func (l Load) wouldStart(rem, marginW float64) bool {
	if l.StartNeedW > 0 {
		return rem >= l.StartNeedW
	}
	need := math.Max(l.FloorW-l.GuaranteedW, 0)
	return need == 0 || rem-marginW >= need
}

// running is whether the load runs or is commanded to.
func (l Load) running() bool { return l.CmdW > 0 || l.DrawW > 0 }

func (l Load) weight() float64 {
	if l.Weight > 0 {
		return l.Weight
	}
	return 1
}

// Wait is what holds a load below the level it could otherwise reach.
type Wait int

// The things a load waits for.
const (
	WaitNone Wait = iota
	// WaitAwaiting: a site measurement has not yet been paired with every
	// load's own, so nothing is started or raised.
	WaitAwaiting
	// WaitGuaranteed: surplus serves another load's guaranteed draw
	// (REQ-GUARANTEED-DRAW-FIRST-001.C3).
	WaitGuaranteed
	// WaitPriority: surplus serves a higher-ranked demand.
	WaitPriority
	// WaitShared: surplus is shared with the other members of its rank.
	WaitShared
	// WaitGiveWay: a lower-ranked load has to give way first.
	WaitGiveWay
	// WaitProtection: a device protection holds an off load from starting, on
	// surplus that would otherwise start it. It marks the hold and changes no
	// ceiling: the grant is what it was, and the decision names the protection
	// (DEF-BINDING-CONSTRAINT, JRN-REVIEW-ENERGY-001.C1).
	WaitProtection
	// WaitRoom: the site's hard limit leaves no room for more.
	WaitRoom
	// WaitCapRoom: the import cap in force leaves no room for more.
	WaitCapRoom
)

// Grant is what the allocator lets one load do.
type Grant struct {
	// CeilW is the most the load may draw in total: a start or raise goes no
	// higher, and a load above it, once the surplus has persisted, is lowered
	// to it. It is never below the load's guaranteed draw.
	CeilW float64
	// Wait names what holds the load below the level its demand could reach,
	// and Why says so in plain words, naming the load or protection.
	Wait Wait
	Why  string
	// Holder, for a forced run other loads keep down, says in plain words what
	// holds the room and what ends the wait.
	Holder string
	// Rank and Group are what the energy ledger attributes by.
	Rank  int
	Group string
}

// Result is the allocation for one decision.
type Result struct {
	// Grants are the loads' grants, in the order the loads were given.
	Grants []Grant
	// RaiseOrder lists the loads by the order in which a start or raise may
	// go ahead, at most one a step: guaranteed draws first, then by rank, then
	// in the order given.
	RaiseOrder []int
	// GiveWayOrder lists the loads by the order in which they give way to a
	// site reading's excess.
	GiveWayOrder []int
}

// Config is what the allocator is tuned by.
type Config struct {
	// GiveWay is how long surplus must have persisted before a load gives way
	// (REQ-GIVE-WAY-001.C2).
	GiveWay time.Duration
	// ExportMarginW is the configured export margin: of the surplus the loads
	// share, this much is left going to the grid, counted once for the site
	// however many loads share the rest. A load's start need already holds the
	// margin, so the start tests judge the raw surplus against it and only the
	// ceilings handed out are cut by it (REQ-RAISE-BOUND-001.C1,
	// OBL-OBJECTIVE-001.C3, REQ-START-SUSTAINED-001.C3).
	ExportMarginW float64
}

// State is the allocator's memory between decisions: since when each load has
// been above the ceiling a higher-ranked demand needs it to give way to.
type State struct {
	Since map[string]time.Time
	// TurnedDown is the loads a forced run has turned down or off and still
	// holds there, which is what lets them say so.
	TurnedDown map[string]bool
}

// Pool is the surplus the loads share: the loads' measured draw less the grid
// reading, paired only once every load has been measured at or after the site
// reading. Where it is not OK nothing is started or raised.
type Pool struct {
	W  float64
	OK bool
	// MidChange is whether the site measurement was taken while any load was
	// mid-change; a give-way is never judged from it
	// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
	MidChange bool
	// Unpaired is a fresh site measurement that no load has been measured
	// after yet (OK is false then): it justifies no judgement, but it is not
	// stale, so a run of surplus it does not break keeps its clock
	// (REQ-GIVE-WAY-001.C2). A stale reading (OK false, Unpaired false)
	// breaks the run (OBL-SAFETY-001.C1, REQ-SUSTAINED-SURPLUS-001.C1).
	Unpaired bool
	// Room is what the site's limits leave the loads.
	Room Room
}

// Allocate is the allocation for loads, given in the installation's order. A
// load that claims less of the others than of itself is given the grant, and
// the give-way time, of an allocation in which it alone claims its own, and is
// told what it is entitled to: no load gives way to it, so it is not told it
// waits for one
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func Allocate(cfg Config, st State, now time.Time, pool Pool, loads []Load) (Result, State) {
	res, next := allocateClaimed(cfg, st, now, pool, loads)
	for i, l := range loads {
		if !(l.OwnClaimW > l.ClaimW) {
			continue
		}
		judged := slicesCloneLoads(loads)
		judged[i].ClaimW, judged[i].unwaited = l.OwnClaimW, true
		own, ownNext := allocateClaimed(cfg, st, now, pool, judged)
		res.Grants[i] = own.Grants[i]
		delete(next.TurnedDown, l.Name)
		if ownNext.TurnedDown[l.Name] {
			if next.TurnedDown == nil {
				next.TurnedDown = map[string]bool{}
			}
			next.TurnedDown[l.Name] = true
		}
		delete(next.Since, l.Name)
		if since, ok := ownNext.Since[l.Name]; ok {
			next.Since[l.Name] = since
		}
	}
	return res, next
}

// allocateClaimed is the allocation of the loads by what each claims of the
// others.
func allocateClaimed(cfg Config, st State, now time.Time, pool Pool, loads []Load) (Result, State) {
	n := len(loads)
	res := Result{Grants: make([]Grant, n)}
	next := State{Since: map[string]time.Time{}, TurnedDown: map[string]bool{}}
	for i, l := range loads {
		res.Grants[i] = Grant{CeilW: math.Max(l.GuaranteedW, 0), Rank: l.Rank, Group: l.Group}
	}
	// An urgent demand ranks ahead of every non-urgent one: the allocator
	// works on the ranks so reckoned, and each grant keeps the demand's own.
	loads = slicesCloneLoads(loads)
	for i := range loads {
		if loads[i].Urgent {
			loads[i].Rank -= urgentRankBase
		}
		if loads[i].holdsFloor() {
			loads[i].GuaranteedW = 0 // a satisfied load claims nothing of the pool
		}
	}
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return loads[order[a]].Rank < loads[order[b]].Rank })
	res.RaiseOrder = raiseOrder(loads, order)
	res.GiveWayOrder = giveWayOrder(loads, order)
	if !pool.OK {
		if pool.Unpaired {
			// The decision starts no give-way clock and advances none, but a
			// dip it shows ends one, judged as a paired decision would judge
			// it: the clock is kept only where that judgement keeps it
			// (REQ-GIVE-WAY-001.C2, DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
			scratch := State{Since: map[string]time.Time{}, TurnedDown: map[string]bool{}}
			judged := append([]Grant(nil), res.Grants...)
			asPaired := pool
			asPaired.OK, asPaired.Unpaired = true, false
			allocatePaired(cfg, st, now, asPaired, loads, order, judged, scratch)
			for k, v := range st.Since {
				if _, kept := scratch.Since[k]; kept {
					next.Since[k] = v
				}
			}
		}
		next.TurnedDown = st.TurnedDown
		holdUnpaired(loads, res.Grants)
		fitNow(pool.Room, loads, res.RaiseOrder, res.Grants)
		return res, next
	}
	allocatePaired(cfg, st, now, pool, loads, order, res.Grants, next)
	fitNow(pool.Room, loads, res.RaiseOrder, res.Grants)
	return res, next
}

// allocatePaired is the allocation of a pool whose site and load measurements
// pair: grants are filled in and next carries the give-way times.
func allocatePaired(cfg Config, st State, now time.Time, pool Pool, loads []Load, order []int, grants []Grant, next State) {
	limited, short := entitle(cfg, pool, loads, order, grants)
	giveWay(cfg, st, now, pool, limited, order, grants, short, next)
	// A load that is off is not said to be limited.
	for i, l := range loads {
		if g := &grants[i]; !(l.CmdW > 0) && !(g.CeilW > 0) {
			switch g.Wait {
			case WaitRoom:
				g.Why = "off: the site's hard limit leaves no room for it"
			case WaitCapRoom:
				g.Why = "off: the import limit leaves no room for it"
			}
		}
	}
	makeRoomForForced(pool.Room, loads, order, grants, st.TurnedDown, next.TurnedDown)
}

// entitle fills grants with what each load is entitled to: its share of the
// surplus and its guaranteed draw, within the room the site's limits leave. It
// gives the loads with their guaranteed draws held to that room, and which
// loads the room holds below what they would otherwise be given.
func entitle(cfg Config, pool Pool, loads []Load, order []int, grants []Grant) ([]Load, []bool) {
	short := make([]bool, len(loads))
	grant := func(loads []Load, grants []Grant, b *budget) {
		rem := unclaimedSurplus(loads, pool)
		covered := claimGuaranteed(loads, order, &rem)
		grantSpare(cfg.ExportMarginW, loads, order, covered, &rem, grants, b)
		for i, l := range loads {
			if l.holdsFloor() {
				grants[i].CeilW, grants[i].Wait, grants[i].Why = l.FloorW, WaitNone, ""
			}
		}
	}
	if !pool.Room.any() {
		grant(loads, grants, nil)
		return loads, short
	}
	free := append([]Grant(nil), grants...)
	grant(loads, free, nil)
	g, b := entitleGuaranteed(pool.Room, loads, order)
	limited := slicesCloneLoads(loads)
	for i := range limited {
		if g[i] < math.Min(limited[i].GuaranteedW, limited[i].ClaimW)-roomEps || !(limited[i].ClaimW > 0) {
			limited[i].GuaranteedW = g[i]
		}
		grants[i].CeilW = math.Max(limited[i].GuaranteedW, 0)
	}
	grant(limited, grants, b)
	for i, l := range loads {
		want := math.Min(free[i].CeilW, math.Max(l.ClaimW, 0))
		if !(l.ClaimW > 0) || !(grants[i].CeilW < want-math.Max(l.StepW, 1)/2) {
			continue
		}
		short[i] = true
		// Below its floor it can run at nothing, so it gives way by stopping.
		if grants[i].CeilW < l.FloorW-roomEps {
			grants[i].CeilW = 0
		}
		if grants[i].Wait == WaitProtection {
			continue
		}
		grants[i].Wait, grants[i].Why = WaitRoom, "held down to keep within the site's hard limit"
		if pool.Room.Capped && g[i] < math.Min(l.GuaranteedW, l.ClaimW) && pool.Room.CapW < pool.Room.HardA/math.Max(l.AmpsPerW, roomEps) {
			grants[i].Wait, grants[i].Why = WaitCapRoom, "held down to keep grid import within its limit"
		}
	}
	return limited, short
}

// urgentRankBase lifts an urgent demand's rank above any listed one.
const urgentRankBase = 1 << 30

func slicesCloneLoads(a []Load) []Load { return append([]Load(nil), a...) }

// holdUnpaired is the grants on a pool that is not paired: nothing is started
// or raised, and no load gives way.
func holdUnpaired(loads []Load, grants []Grant) {
	for i, l := range loads {
		grants[i].CeilW = math.Max(math.Max(l.CmdW, l.GuaranteedW), 0)
		grants[i].Wait, grants[i].Why = WaitAwaiting, "waiting for every load's own measurement first"
	}
}

// unclaimedSurplus is the pool less what loads that cannot take surplus but
// draw hold: they are counted at their measured draw, as house load is.
func unclaimedSurplus(loads []Load, pool Pool) float64 {
	rem := math.Max(pool.W, 0)
	for _, l := range loads {
		if !l.TakesSpare && l.GuaranteedW <= 0 && l.DrawW > 0 {
			rem -= l.DrawW
		}
	}
	return math.Max(rem, 0)
}

// claimGuaranteed lets guaranteed draws claim the surplus first, in priority
// order, whatever any surplus-only demand's rank
// (REQ-GUARANTEED-DRAW-FIRST-001.C1). It gives what each was covered.
func claimGuaranteed(loads []Load, order []int, rem *float64) []float64 {
	covered := make([]float64, len(loads))
	for _, i := range order {
		w := loads[i].GuaranteedW
		if c := loads[i].ClaimW; c > 0 {
			// One capped for drawing less than offered claims its capped
			// level, on a forced run or other guaranteed draw too: what it
			// does not draw passes on (REQ-UNCOMMANDED-DRAW-001.C2,
			// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
			w = math.Min(w, c)
		}
		covered[i] = math.Min(w, *rem)
		*rem -= covered[i]
	}
	return covered
}

// grantSpare gives the spare surplus by rank; the members of one rank share it.
// Each rank is handed what is left of the surplus less the export margin, so
// the ceilings of all ranks together leave the margin once
// (REQ-RAISE-BOUND-001.C1, OBL-OBJECTIVE-001.C3): a running load's floor and a
// sole load's reserved start need, which holds the margin already, are
// judged on the raw surplus.
func grantSpare(marginW float64, loads []Load, order []int, covered []float64, rem *float64, grants []Grant, b *budget) {
	n := len(loads)
	var spareHolders []string
	for k := 0; k < n; {
		j := k
		for j < n && loads[order[j]].Rank == loads[order[k]].Rank {
			j++
		}
		var members []int
		for _, i := range order[k:j] {
			l := loads[i]
			if !l.TakesSpare || l.StepW < 0 {
				continue
			}
			if !l.running() && l.HeldBy != "" {
				// A protection holds it off: its share passes on. Where the
				// surplus left would otherwise start it, the grant says so.
				if l.wouldStart(*rem, marginW) {
					grants[i].Wait = WaitProtection
				}
				continue
			}
			members = append(members, i)
		}
		remBefore := *rem
		take := share(marginW, loads, members, *rem, b)
		fitsW := map[int]float64{}
		for _, i := range members {
			fitsW[i] = b.fitsW(loads, i)
		}
		for _, i := range members {
			if b != nil {
				b.take(i, b.useA(loads, i, take[i]))
			}
		}
		var held []string
		for _, i := range members {
			used := take[i]
			if len(members) == 1 && loads[i].starting() {
				// The reserved start need holds the margin: only the rest is
				// used, so the ranks below count the margin once.
				used = math.Max(used-marginW, 0)
			}
			*rem -= used
			if take[i] > 0 {
				held = append(held, loads[i].Name)
			}
		}
		for _, i := range members {
			l := loads[i]
			g := &grants[i]
			g.CeilW = l.GuaranteedW + take[i]
			if l.starting() && take[i] > 0 && len(members) == 1 {
				// What is reserved to start it lowers other loads' ceilings only: its
				// own grant is as it was, the level its start may go to out of the
				// surplus (an on/off load's is its floor).
				g.CeilW = l.GuaranteedW + roundDown(math.Min(math.Min(math.Max(remBefore-marginW, 0), math.Max(l.MaxW-l.GuaranteedW, 0)), fitsW[i]+roomEps), l.StepW)
				if b != nil {
					// The room it may start into is taken, not the surplus
					// reserved to start it.
					b.leftA += b.useA(loads, i, take[i]) - b.useA(loads, i, g.CeilW-l.GuaranteedW)
				}
			}
			if l.MaxW > 0 && g.CeilW > l.MaxW {
				g.CeilW = l.MaxW
			}
			if g.CeilW < l.GuaranteedW {
				g.CeilW = l.GuaranteedW
			}
			if g.CeilW < l.MaxW {
				g.Wait, g.Why = waitFor(loads, i, covered, spareHolders, held)
				// A running sole member given all the surplus left, less the
				// margin, is held by the surplus itself, which its own control
				// names, not by a guaranteed draw already taken out of it.
				if g.Wait == WaitGuaranteed && len(members) == 1 && l.running() &&
					g.CeilW >= l.GuaranteedW+roundDown(math.Max(remBefore-marginW, 0), l.StepW) {
					g.Wait, g.Why = WaitNone, ""
				}
			}
		}
		spareHolders = append(spareHolders, held...)
		k = j
	}
}

// giveWay holds a load above its ceiling to it only for a higher-ranked demand
// that wants more, and only once that has persisted; next carries the times.
func giveWay(cfg Config, st State, now time.Time, pool Pool, loads []Load, order []int, grants []Grant, short []bool, next State) {
	alt := pendingCeilings(cfg, st, now, pool, loads, order, grants)
	// Where the loads are counted above the hard limit, those above their
	// entitlement are lowered at once.
	counted := 0.0
	for _, l := range loads {
		counted += l.CountA
	}
	over := pool.Room.HardA > 0 && counted > pool.Room.HardA+roomEps
	for i, l := range loads {
		g := &grants[i]
		if !(g.CeilW < l.CmdW) || l.CannotReduce || l.holdsFloor() {
			// A satisfied load is held at its floor at once, not by a give-way.
			// REQ-GIVE-WAY-001.C1: a load that cannot be lowered now (lost,
			// unavailable or faulted) cannot give way, so none waits for it.
			delete(next.Since, l.Name)
			continue
		}
		wanted := wantedBy(loads, order, grants, l)
		byRoom := false
		if short[i] {
			// Above its entitlement under a limit, it gives way once another
			// load that is not a forced run is entitled to more than it has,
			// whatever their ranks.
			if w := roomWantedBy(loads, order, grants, l); w != "" {
				wanted, byRoom = w, true
			}
			if over && l.CmdW > 0 {
				delete(next.Since, l.Name)
				continue
			}
		}
		if wanted == "" {
			g.CeilW = l.CmdW // nothing above it needs the surplus: its own control judges it
			delete(next.Since, l.Name)
			continue
		}
		since, ok := st.Since[l.Name]
		if !ok {
			since = now
		}
		next.Since[l.Name] = since
		if pool.MidChange {
			// The site measurement was taken while a load was mid-change, so
			// the pool is understated for a lowering: each load keeps its level
			// until a clean measurement arrives
			// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY,
			// REQ-GIVE-WAY-001.C2). The hold ends with each load's own change plus its
			// response time; the allocator never changes a held load, so it cannot
			// starve itself.
			g.CeilW, g.Wait = l.CmdW, WaitAwaiting
			g.Why = "waiting for a site measurement that no load was mid-change at"
		} else if now.Sub(since) < cfg.GiveWay && byRoom {
			g.CeilW = l.CmdW
		} else if now.Sub(since) < cfg.GiveWay {
			// The surplus has not persisted: no give-way yet. The load takes
			// what its own control would get were the waiting higher-ranked
			// demands not taking spare, which may be a rise, and is not held for
			// them (DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS, REQ-GIVE-WAY-001.C2).
			// Those demands' own draw still counts as house load, so the load
			// never takes more than the surplus that is spare; since, the
			// waiting demands' grants and their start-need judgement are as
			// they were.
			g.CeilW, g.Wait, g.Why = alt[i].CeilW, alt[i].Wait, alt[i].Why
		}
		why := "waiting for " + l.Name + " to give way"
		if l.NotFollowing {
			why = l.Name + " was asked to turn down and has not"
		} else if now.Sub(since) < cfg.GiveWay {
			why += " once the surplus has lasted " + plain.Duration(cfg.GiveWay)
		} else if l.HeldBy != "" && g.CeilW < l.FloorW {
			why += ". " + l.Name + " " + l.HeldBy
		}
		for j, o := range loads {
			if (wants(o, grants[j], l) || byRoom && roomWants(o, grants[j], l)) && grants[j].Wait != WaitAwaiting {
				grants[j].Wait, grants[j].Why = WaitGiveWay, why
			}
		}
	}
}

// wants is whether load o, granted g, wants the surplus that l holds: a
// higher-ranked load that wants more than it draws, or a member of l's own
// rank (one share group) that is off and whose granted ceiling is above its command. The
// grant of an off member is above its command only where its start is judged
// feasible on the share rounded to its step, so nothing lowers for a start it
// cannot make (REQ-GUARANTEED-DRAW-FIRST-001.C4, REQ-START-SUSTAINED-001.C3).
func wants(o Load, g Grant, l Load) bool {
	if !o.TakesSpare || o.unwaited || !(g.CeilW > o.CmdW) {
		return false
	}
	if o.Rank < l.Rank {
		return true
	}
	return o.Rank == l.Rank && o.Name != l.Name && o.off()
}

// wantedBy names the first load that wants the surplus l holds (see wants).
func wantedBy(loads []Load, order []int, grants []Grant, l Load) string {
	for _, j := range order {
		o := loads[j]
		if wants(o, grants[j], l) {
			return o.Name
		}
	}
	return ""
}

// roomWants is whether load o, granted g, is entitled to more than it has and
// so waits for the room l holds.
func roomWants(o Load, g Grant, l Load) bool {
	return o.Name != l.Name && !o.Forced && !o.unwaited && o.ClaimW > 0 && g.CeilW > o.CmdW
}

// roomWantedBy names the first load waiting for room l holds.
func roomWantedBy(loads []Load, order []int, grants []Grant, l Load) string {
	for _, j := range order {
		if roomWants(loads[j], grants[j], l) {
			return loads[j].Name
		}
	}
	return ""
}

// pendingCeilings is, for each load whose give-way is pending (a higher-ranked
// demand waits and the surplus has not persisted for the give-way time), what
// that load gets were the higher-ranked demands that wait to start from off not
// taking spare: they draw nothing, so nothing is counted twice, and a
// higher-ranked load that runs keeps its raise ahead of the others. It is one
// allocation over all the loads, so the pending loads share the spare surplus
// by rank. A pending load that the allocation would lower keeps its level, and
// the rises give back what those keep, lowest rank first, so together the
// pending loads never take more than the spare surplus
// (DEC-CONTINUOUS-LOADS-ABSORB-TRANSIENTS). Other entries are zero.
func pendingCeilings(cfg Config, st State, now time.Time, pool Pool, loads []Load, order []int, grants []Grant) []Grant {
	var pend []int
	below := 0
	for i, l := range loads {
		if !(grants[i].CeilW < l.CmdW) || l.CannotReduce || l.holdsFloor() || wantedBy(loads, order, grants, l) == "" {
			continue
		}
		since, ok := st.Since[l.Name]
		if !ok {
			since = now
		}
		if now.Sub(since) >= cfg.GiveWay {
			continue
		}
		pend = append(pend, i)
		below = max(below, l.Rank)
	}
	if len(pend) == 0 {
		return make([]Grant, len(loads))
	}
	alt := slicesCloneLoads(loads)
	for j, o := range loads {
		if o.Rank <= below && o.TakesSpare && grants[j].CeilW > o.CmdW && !o.running() {
			alt[j].TakesSpare = false
		}
	}
	ag := make([]Grant, len(alt))
	for i, a := range alt {
		ag[i] = Grant{CeilW: math.Max(a.GuaranteedW, 0), Rank: a.Rank, Group: a.Group}
	}
	rem := unclaimedSurplus(alt, pool)
	covered := claimGuaranteed(alt, order, &rem)
	grantSpare(cfg.ExportMarginW, alt, order, covered, &rem, ag, nil)
	kept := 0.0
	for _, i := range pend {
		if ag[i].CeilW < loads[i].CmdW {
			kept += loads[i].CmdW - ag[i].CeilW
			ag[i].CeilW = loads[i].CmdW
		}
	}
	for k := len(order) - 1; k >= 0 && kept > 0; k-- {
		i := order[k]
		for _, p := range pend {
			if p == i && ag[i].CeilW > loads[i].CmdW {
				give := math.Min(kept, ag[i].CeilW-loads[i].CmdW)
				ag[i].CeilW -= give
				kept -= give
			}
		}
	}
	return ag
}

// plural is one when n is one, else many.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// waitFor names what holds load i below its maximum: another load's
// guaranteed draw that surplus serves, a higher rank's spare draw, or the
// members of its own rank.
func waitFor(loads []Load, i int, covered []float64, spareHolders, members []string) (Wait, string) {
	var gh []string
	for j, c := range covered {
		if j != i && c > 0 {
			gh = append(gh, loads[j].Name)
		}
	}
	switch {
	case len(spareHolders) > 0:
		return WaitPriority, "surplus serves the higher-ranked " + plural(len(spareHolders), "demand", "demands") + " of " + strings.Join(spareHolders, ", ")
	case len(gh) > 0:
		return WaitGuaranteed, "surplus serves the guaranteed " + plural(len(gh), "draw", "draws") + " of " + strings.Join(gh, ", ")
	}
	var others []string
	for _, m := range members {
		if m != loads[i].Name {
			others = append(others, m)
		}
	}
	if len(others) > 0 {
		verb := "shares"
		if len(others) > 1 {
			verb = "share"
		}
		return WaitShared, "surplus is in use by " + strings.Join(others, ", ") + ", which " + verb + " its rank"
	}
	return WaitNone, ""
}

// share splits rem among the members of one rank: equally, or by weight, each
// within its own bounds. A member that runs keeps at least its floor while the
// surplus covers every running member's floor; one that is off and has a start
// rule of its own is reserved the surplus that rule needs, all of it or none,
// so a lower rank gives way only for a start that can happen
// (OBL-OBJECTIVE-001.C5, REQ-SURPLUS-PASSES-ON-001.C2) where it is the rank's only member; another that is off
// starts only where its share reaches its floor, so the set is not stopped and started in
// turn (REQ-START-SUSTAINED-001.C3). A share a member cannot use goes to the
// others (REQ-GUARANTEED-DRAW-FIRST-001.C4). Shares are in whole steps, rounded
// down, so the split holds within a step of the load.
func share(marginW float64, loads []Load, members []int, rem float64, b *budget) map[int]float64 {
	out := map[int]float64{}
	if len(members) == 0 || rem <= 0 {
		return out
	}
	// Only a rank of one is reserved a start need: members of a group start on
	// their own floor share, alongside those running (REQ-START-SUSTAINED-001.C3).
	sole := len(members) == 1
	active := startable(loads, members, rem, b)
	for len(active) > 0 {
		lo, hi, sumLo := shareBounds(loads, active, sole, b)
		// The shares are cut from the surplus less the export margin, but never
		// below what keeps the running members at their floors; a sole load
		// reserved its start need has the margin in the need.
		spare := rem
		if marginW > 0 && !(sole && loads[active[0]].starting()) {
			spare = math.Max(rem-marginW, math.Min(rem, sumLo))
		}
		var s map[int]float64
		if sumLo > rem || floorsOverRoom(loads, active, lo, b) {
			s = floorsInOrder(loads, active, lo, rem, b)
		} else {
			fit := b
			if sole && loads[active[0]].starting() {
				fit = nil // its floor fits: the reserved need is surplus, not room
			}
			s = fill(loads, active, lo, hi, spare, fit)
		}
		worst := largestStartDeficit(loads, active, s, sole)
		if worst >= 0 {
			// This member cannot start on its share: it is left out and the
			// others share what it would have had.
			active = removeIdx(active, worst)
			continue
		}
		settleShares(loads, active, s, sole, out)
		if !sole {
			reserveStarts(loads, active, lo, hi, rem, out, b)
		}
		return out
	}
	return out
}

// shareBounds is the least and the most each member may be shared beyond its
// guaranteed draw, within the room of the hard limit, and the sum of the
// least: a running member's floor, and no more than its ceiling, its reserve
// and the room allow, or for a sole starting load its reserved start need.
func shareBounds(loads []Load, active []int, sole bool, b *budget) (lo, hi map[int]float64, sumLo float64) {
	lo, hi = map[int]float64{}, map[int]float64{}
	for _, i := range active {
		l := loads[i]
		room := math.Max(l.MaxW-l.GuaranteedW, 0)
		if b != nil {
			if f := b.fitsW(loads, i); f < room {
				room = roundDown(f+roomEps, l.StepW)
			}
		}
		if l.ReserveW > 0 && l.running() {
			room = math.Min(room, math.Max(l.ReserveW-l.GuaranteedW, 0))
		}
		hi[i] = room
		if sole && l.starting() {
			// Reserved its start need where its floor fits the room.
			hi[i] = l.StartNeedW
			if b != nil && math.Max(l.FloorW-l.GuaranteedW, 0) > math.Min(b.extraW[i], b.fitsW(loads, i))+roomEps {
				hi[i] = 0
			}
		}
		if l.running() {
			lo[i] = math.Min(math.Max(l.FloorW-l.GuaranteedW, 0), room)
		}
		sumLo += lo[i]
	}
	return lo, hi, sumLo
}

// floorsOverRoom is whether the members' least shares together take more of the
// hard limit than is left.
func floorsOverRoom(loads []Load, active []int, lo map[int]float64, b *budget) bool {
	if b == nil {
		return false
	}
	a := 0.0
	for _, i := range active {
		a += b.costA(i, b.useA(loads, i, lo[i]))
	}
	return a > b.leftA+roomEps
}

// floorsInOrder is the shares where the surplus or the room cannot hold every
// running member at its floor: those first in the installation's order keep it.
func floorsInOrder(loads []Load, active []int, lo map[int]float64, rem float64, b *budget) map[int]float64 {
	s := map[int]float64{}
	left, leftA := rem, math.Inf(1)
	if b != nil {
		leftA = b.leftA
	}
	for _, i := range active {
		a := 0.0
		if b != nil {
			a = b.costA(i, b.useA(loads, i, lo[i]))
		}
		if lo[i] > 0 && lo[i] <= left && a <= leftA+roomEps {
			s[i], left, leftA = lo[i], left-lo[i], leftA-a
		}
	}
	return s
}

// startable is the members of a rank that may take a share: those that run, and
// those that are off and whose start the surplus covers. A member off starts on
// its own start need, its floor with the export margin and hysteresis less its
// grant allowance, the need a load outside any group has; several that are off
// start in the installation's order, each one's floor part stacking on those
// before it and the margin and hysteresis counted once for the group. A member
// the surplus cannot cover this way is left out and the others share what
// remains. A start is judged here on the start need alone: the weighted split
// in share can still hold a member off whose share would not reach its floor,
// and nothing lowers for a member that is not granted
// (REQ-START-SUSTAINED-001.C3, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
func startable(loads []Load, members []int, rem float64, b *budget) []int {
	out := make([]int, 0, len(members))
	avail := rem
	leftA := math.Inf(1)
	if b != nil {
		leftA = b.leftA
		for _, i := range members {
			if l := loads[i]; !l.off() {
				leftA -= b.costA(i, b.useA(loads, i, math.Max(l.FloorW-l.GuaranteedW, 0)))
			}
		}
	}
	for _, i := range members {
		if l := loads[i]; !l.off() {
			avail -= math.Max(l.FloorW-l.GuaranteedW, 0)
		}
	}
	stacked, tail := 0.0, 0.0
	stopped := false
	for _, i := range members {
		l := loads[i]
		if !l.off() {
			out = append(out, i)
			continue
		}
		part := math.Max(l.FloorW-l.GuaranteedW, 0)
		t := 0.0
		if l.StartNeedW > 0 {
			t = math.Max(l.StartNeedW-part, 0)
		}
		if stopped || avail < stacked+part+math.Max(tail, t) {
			stopped = true // every member after it needs more
			continue
		}
		// Off, it has a share only where its floor fits the room beside the
		// floors of the members running (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
		if a := b.useA(loads, i, part); a > leftA+roomEps {
			continue
		} else {
			leftA -= a
		}
		stacked, tail = stacked+part, math.Max(tail, t)
		out = append(out, i)
	}
	return out
}

// off is whether the load is a member that has still to start: it does not run
// and its guaranteed draw does not reach its floor.
func (l Load) off() bool { return !l.running() && l.GuaranteedW < l.FloorW }

// largestStartDeficit rounds each member's share in s down to its step and
// returns the member whose share falls furthest short of what its start needs
// (the reserved start need for a sole starting load, otherwise its floor), or -1
// when every member that is to start can (REQ-START-SUSTAINED-001.C3).
func largestStartDeficit(loads []Load, active []int, s map[int]float64, sole bool) int {
	worst, deficit := -1, 0.0
	for _, i := range active {
		l := loads[i]
		if sole && l.starting() {
			// Reserved whole or not at all, never rounded to a step.
			if s[i] > 0 && s[i] < l.StartNeedW-1e-9 {
				if d := l.StartNeedW - s[i]; d > deficit {
					worst, deficit = i, d
				}
			}
			continue
		}
		s[i] = roundDown(s[i], l.StepW)
		if !l.running() && l.GuaranteedW < l.FloorW && s[i] > 0 && l.GuaranteedW+s[i] < l.FloorW {
			if d := l.FloorW - l.GuaranteedW - s[i]; d > deficit {
				worst, deficit = i, d
			}
		}
	}
	return worst
}

// settleShares writes into out each member's final share: a sole starting load
// gets its whole start need or nothing, and an off member whose share does not
// reach its floor gets nothing (OBL-OBJECTIVE-001.C5, REQ-START-SUSTAINED-001.C3).
func settleShares(loads []Load, active []int, s map[int]float64, sole bool, out map[int]float64) {
	for _, i := range active {
		l := loads[i]
		if sole && l.starting() {
			if s[i] < l.StartNeedW-1e-9 {
				s[i] = 0
			} else {
				s[i] = l.StartNeedW
			}
		} else if !l.running() && l.GuaranteedW < l.FloorW && l.GuaranteedW+s[i] < l.FloorW {
			s[i] = 0
		}
		out[i] = s[i]
	}
}

// reserveStarts holds the members of a group that run to what is left of rem
// once the start of each member that is off has its need: the floor parts
// stacked and the margin and hysteresis once, the need startable counted. A
// member that starts on a share smaller than that need would never pass its own
// start test, so the running members give way to the need and not only to the
// share (REQ-GUARANTEED-DRAW-FIRST-001.C4, REQ-START-SUSTAINED-001.C3). They
// are lowered no further than their floors, which startable has kept covered,
// and no more than the share took from them, so the group never takes more than
// rem; once the member runs there is no reserve and the weights apply.
func reserveStarts(loads []Load, active []int, lo, hi map[int]float64, rem float64, out map[int]float64, b *budget) {
	var running []int
	stacked, tail := 0.0, 0.0
	for _, i := range active {
		l := loads[i]
		switch {
		case l.running():
			running = append(running, i)
		case l.GuaranteedW < l.FloorW && out[i] > 0:
			part := math.Max(l.FloorW-l.GuaranteedW, 0)
			stacked += part
			if l.StartNeedW > 0 {
				tail = math.Max(tail, math.Max(l.StartNeedW-part, 0))
			}
		}
	}
	if len(running) == 0 || stacked == 0 {
		return
	}
	room := rem - stacked - tail
	sum := 0.0
	for _, i := range running {
		sum += out[i]
	}
	if sum <= room {
		return
	}
	for i, v := range fill(loads, running, lo, hi, room, b) {
		out[i] = math.Min(out[i], math.Max(roundDown(v, loads[i].StepW), lo[i]))
	}
}

// fill is the weighted split of rem within [lo, hi] per member: the share of
// each is its weight times one factor, held to its bounds, with the factor
// found so the shares sum to rem or every member is at its upper bound.
func fill(loads []Load, active []int, lo, hi map[int]float64, rem float64, b *budget) map[int]float64 {
	overRoom := func(m map[int]float64) bool {
		if b == nil {
			return false
		}
		a := 0.0
		for _, i := range active {
			a += b.costA(i, b.useA(loads, i, m[i]))
		}
		return a > b.leftA+roomEps
	}
	sumHi := 0.0
	for _, i := range active {
		sumHi += hi[i]
	}
	out := map[int]float64{}
	if sumHi <= rem && !overRoom(hi) {
		for _, i := range active {
			out[i] = hi[i]
		}
		return out
	}
	at := func(f float64) (map[int]float64, float64) {
		m, t := map[int]float64{}, 0.0
		for _, i := range active {
			v := math.Min(math.Max(f*loads[i].weight(), lo[i]), hi[i])
			m[i], t = v, t+v
		}
		return m, t
	}
	lowF, highF := 0.0, rem/minWeight(loads, active)+1
	for range 80 {
		mid := (lowF + highF) / 2
		if m, t := at(mid); t > rem || overRoom(m) {
			highF = mid
		} else {
			lowF = mid
		}
	}
	out, _ = at(lowF)
	return out
}

func minWeight(loads []Load, active []int) float64 {
	m := math.Inf(1)
	for _, i := range active {
		m = math.Min(m, loads[i].weight())
	}
	return m
}

func roundDown(w, step float64) float64 {
	if step <= 0 {
		return w
	}
	return math.Floor(w/step+1e-9) * step
}

func removeIdx(a []int, v int) []int {
	out := a[:0:0]
	for _, x := range a {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

// raiseOrder is the order in which a start or raise goes ahead, one a step:
// a load whose guaranteed draw is not yet reached first, then by rank.
func raiseOrder(loads []Load, byRank []int) []int {
	var first, rest []int
	for _, i := range byRank {
		if l := loads[i]; l.GuaranteedW > l.CmdW {
			first = append(first, i)
		} else {
			rest = append(rest, i)
		}
	}
	return append(first, rest...)
}

// giveWayOrder lists the loads by the order in which they give way to a site
// reading's excess: lowest-ranked demand first and urgent demands, which
// byRank ranks ahead of every other, last
// (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME,
// REQ-CAP-REDUCTION-001.C3). Equal ranks keep the installation's order.
func giveWayOrder(loads []Load, byRank []int) []int {
	out := append([]int(nil), byRank...)
	sort.SliceStable(out, func(a, b int) bool { return loads[out[a]].Rank > loads[out[b]].Rank })
	return out
}
