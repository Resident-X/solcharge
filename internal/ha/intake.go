package ha

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/loop"
)

// RequestLoop is the control loop as the request intake uses it: a check that
// names every problem the request rules find and changes nothing, the request
// itself, and its withdrawal (REQ-REQUEST-PROMPTNESS-001.C2).
type RequestLoop interface {
	CheckRequest(name string, r request.Request) error
	Request(name string, r request.Request) error
	Withdraw(name string, kind request.Kind) error
	// PreviewRequest and PreviewWithdraw say what the request, or its
	// withdrawal, would do now; they change nothing (OBL-USABILITY-001.C3).
	PreviewRequest(name string, r request.Request) (loop.RequestPreview, error)
	PreviewWithdraw(name string, kind request.Kind) (loop.RequestPreview, error)
}

// RequestLoad is what the intake knows of one load before judging a request of
// it: the lowest and the greatest power it may be commanded at, from the
// installation configuration, and the bounds the standing policy sets on its
// one-off requests (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
type RequestLoad struct {
	Name     string
	FloorW   float64
	CeilingW float64
	Policy   config.OneOffLimits
}

// plainIDPrefix starts the id each press of a plain control is answered under.
// A command whose id starts with it is ignored, like one with no id.
const plainIDPrefix = "press-"

// MostForcedW is the greatest power a forced run of the load may draw: the
// standing policy's, and never more than the hard limit, which is also what
// an unset one is (OBL-SAFETY-001.C3).
func (l RequestLoad) MostForcedW() float64 {
	if l.Policy.MaxForcedRunW > 0 && l.Policy.MaxForcedRunW < l.CeilingW {
		return l.Policy.MaxForcedRunW
	}
	return l.CeilingW
}

// RequestOptions are what a request intake runs on.
type RequestOptions struct {
	Clock clock.Clock
	// Base is the base topic of the home-automation names.
	Base  string
	Loop  RequestLoop
	Loads []RequestLoad
	// MaxTargetKWh is the most energy a target or a forced run's energy bound
	// may be, in kWh; zero takes the default.
	MaxTargetKWh float64
	// AnswerTime is how soon after a request reaches the program its answer is
	// published (REQ-HA-REQUEST-ANSWER-001.C3).
	AnswerTime time.Duration
	// Log is where a failure to publish an answer is reported.
	Log io.Writer
	// Changed is told, from the worker, that what the plain controls show has
	// changed, so the view is published again. It only hands off.
	Changed func()
	// Policy, where set, has the intake take the owner's changes of the
	// standing policy on the site's policy command topic.
	Policy *PolicyOptions
}

// PolicyOptions are what the intake takes a change of the standing policy
// with (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
type PolicyOptions struct {
	// Start is the policy in force when the intake starts, and Source says in
	// words where it came from.
	Start  config.Policy
	Source string
	// Check names every problem the installation configuration's checker finds
	// in a policy document, in plain words, and changes nothing.
	Check func(doc []byte) (config.Policy, []string)
	// Apply puts an accepted policy in force: the control loop, the site link
	// and the state file. doc is the policy in the document shape it is
	// published in.
	Apply func(p config.Policy, doc json.RawMessage)
	// Preview is what an accepted policy would do today were it put in force
	// now; it changes nothing (OBL-USABILITY-001.C3).
	Preview func(p config.Policy) []loop.TodayDemand
}

// Where the policy in force comes from, in words.
const (
	SourceFile  = "the installation configuration"
	SourceOwner = "the owner's last accepted change"
)

// policyCmdLeaf is the policy command topic's place below the site device's.
const policyCmdLeaf = "policy/command"

// Offers is which plain controls a load's device announces.
type Offers struct{ Stop, ForcedRun, Target bool }

// PanelState is what a load's plain controls show beyond the decision: the
// minutes and the target last entered, and the latest request's answer.
type PanelState struct {
	Minutes, TargetKWh      float64
	HaveMinutes, HaveTarget bool
	Answer, AnswerFull      string
	HaveAnswer              bool
}

// RequestPanel is what the publisher announces and shows of the plain
// controls.
type RequestPanel interface {
	Offers(load string) Offers
	State(load string) PanelState
	// MaxTargetKWh is the most a session target control may be set to.
	MaxTarget() float64
	// Answers are the latest answers, newest first, each as the answer topic
	// carries it.
	Answers() []json.RawMessage
}

// Plain control keys, by the leaf of the control's topic below the load's.
const (
	keyStop       = "stop"
	keyForced     = "forced_run"
	keyMinutes    = "forced_run_minutes"
	keyTargetKWh  = "session_target_kwh"
	keyAnswer     = "request_answer"
	keyCommand    = "command"
	commandLeaf   = "command"
	maxQueuedReqs = 64
	maxRemembered = 4096
	// keyAnswers is the site entity that holds the latest answers, and
	// maxAnswers how many it holds.
	keyAnswers = "answers"
	maxAnswers = 10
)

// plainControls are the plain controls the program offers on a load, by key:
// the kinds of action a press takes. A gate over the answered commands reads
// them (OBL-USABILITY-001.C4).
var plainControls = []string{keyStop, keyForced, keyMinutes, keyTargetKWh}

// MaxCommandText is the most characters the request command entity takes: the
// most the home-automation system allows a text entity.
const MaxCommandText = 255

// MaxForcedMinutes is the most minutes the forced-run control takes.
const MaxForcedMinutes = 10080

// Intake receives one-off requests from the home-automation system, judges
// each against the installation configuration and the standing policy
// together with the request rules, hands an accepted one to the loop, and
// publishes the answer (DEC-HA-CARD-AND-ANSWERED-COMMANDS). It is a seam of its
// own beside the household controls of simulated devices: its own worker, its
// own answer path, and refusal, not dropping, when requests arrive faster than
// they are handled. Receive only hands off and returns (OBL-SAFETY-001.C11).
type Intake struct {
	o      RequestOptions
	loads  map[string]RequestLoad // by name
	slugs  map[string]string      // slug to load name, then names
	byName map[string]string      // name to slug

	// lim is the bounds the policy in force sets on one-off requests, read at
	// the time a request is judged and a control offered, never from a copy
	// made at the start.
	lim atomic.Pointer[limits]

	mu       sync.Mutex
	polDoc   string
	polFrom  string
	conn     Conn
	queue    []received
	seen     map[string]bool // ids of accepted commands
	pending  map[string]bool // ids queued or being judged
	seenList []string
	plain    int
	panel    map[string]*PanelState
	// recent is the latest answers, newest first, as published; held in
	// memory only, so none outlives a restart.
	recent []json.RawMessage
	closed bool

	wake chan struct{}
	stop chan struct{}
	done chan struct{}
}

// limits are the bounds of the standing policy in force on one-off requests.
type limits struct {
	byLoad    map[string]config.OneOffLimits
	maxTarget float64
}

// received is one request waiting for the worker.
type received struct {
	policy   bool // a change of the standing policy, not a request of a load
	at       time.Time
	slug     string // the load as the topic named it
	id       string
	fields   map[string]json.RawMessage
	plain    *plainPress
	overflow bool
	reserved bool // the id is one the plain controls' answers use
}

// plainPress is a press of one of a load's plain controls.
type plainPress struct {
	key     string
	payload string
}

// NewIntake is a running request intake. It publishes nothing until it has a
// connection ([Intake.Attach]).
func NewIntake(o RequestOptions) *Intake {
	if o.AnswerTime <= 0 {
		o.AnswerTime = 5 * time.Second
	}
	if o.MaxTargetKWh <= 0 {
		o.MaxTargetKWh = demand.DefaultMaxTargetKWh
	}
	i := &Intake{o: o, loads: map[string]RequestLoad{}, slugs: map[string]string{}, byName: map[string]string{},
		seen: map[string]bool{}, pending: map[string]bool{}, panel: map[string]*PanelState{},
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	names := make([]string, len(o.Loads))
	for k, l := range o.Loads {
		names[k] = l.Name
		i.loads[l.Name] = l
		i.panel[l.Name] = &PanelState{}
	}
	for k, s := range slugsOf(names) {
		i.slugs[s], i.byName[names[k]] = names[k], s
	}
	lm := &limits{byLoad: map[string]config.OneOffLimits{}, maxTarget: o.MaxTargetKWh}
	for _, l := range o.Loads {
		lm.byLoad[l.Name] = l.Policy
	}
	i.lim.Store(lm)
	if o.Policy != nil {
		i.polDoc, i.polFrom = policyDocument(o.Policy.Start), o.Policy.Source
	}
	go i.work()
	return i
}

// policyDocument is the policy as the one document it is published in and the
// change command takes it: the command's own shape, less its id.
func policyDocument(p config.Policy) string {
	b, _ := json.Marshal(map[string]any{"policy": p.Document()}) // maps of text and numbers: cannot fail
	return string(b)
}

// load is the named load as the policy in force bounds it.
func (i *Intake) load(name string) (RequestLoad, bool) {
	l, ok := i.loads[name]
	if ok {
		l.Policy = i.lim.Load().byLoad[name]
	}
	return l, ok
}

// PolicyTopic is the topic the owner's changes of the standing policy are
// published on.
func (i *Intake) PolicyTopic() string { return i.o.Base + "/site/" + policyCmdLeaf }

// Policy is the standing policy in force as the one document it is published
// in, and where it came from.
func (i *Intake) Policy() (doc, source string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.polDoc, i.polFrom
}

func (i *Intake) topic(slug, leaf string) string { return i.o.Base + "/load/" + slug + "/" + leaf }

// AnswerTopic is the one topic every request's answer is published on.
func (i *Intake) AnswerTopic() string { return i.o.Base + "/answer" }

// CommandTopic is the topic a load takes its requests on.
func (i *Intake) CommandTopic(load string) string { return i.topic(i.byName[load], commandLeaf) }

// Topics are the broker topics the intake listens on: every load's command
// topic, by one filter so a command to a load the program does not know is
// answered, and each plain control's.
func (i *Intake) Topics() []string {
	ts := []string{i.o.Base + "/load/+/" + commandLeaf}
	if i.o.Policy != nil {
		ts = append(ts, i.PolicyTopic())
	}
	// Every plain control is listened on whatever the policy in force allows,
	// since a change of the policy can withdraw a control while a request made
	// from it is still in force, and it must still be cancelled from there; a
	// press of a control that is not offered is ignored (see route).
	for _, k := range plainControls {
		ts = append(ts, i.o.Base+"/load/+/"+k+"/set")
	}
	return ts
}

// Handles reports whether the topic is one the intake takes.
func (i *Intake) Handles(topic string) bool {
	if i.o.Policy != nil && topic == i.PolicyTopic() {
		return true
	}
	_, _, ok := i.route(topic)
	return ok
}

// route reads a topic as a load's command topic (key empty) or one of its
// plain controls'.
func (i *Intake) route(topic string) (slug, key string, ok bool) {
	rest, found := strings.CutPrefix(topic, i.o.Base+"/load/")
	if !found {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	switch {
	case len(parts) == 2 && parts[1] == commandLeaf:
		return parts[0], "", true
	case len(parts) == 3 && parts[2] == "set":
		s, known := i.slugs[parts[0]]
		if !known {
			return "", "", false
		}
		of := i.Offers(s)
		switch parts[1] {
		case keyStop:
			return parts[0], parts[1], of.Stop || i.held(s, request.Stop)
		case keyForced:
			return parts[0], parts[1], of.ForcedRun || i.held(s, request.Forced)
		case keyMinutes:
			return parts[0], parts[1], of.ForcedRun
		case keyTargetKWh:
			return parts[0], parts[1], of.Target
		}
	}
	return "", "", false
}

// held is whether a request of the kind is in force on the load: a control
// whose request is in force stays answered, so the request can be cancelled
// from it though the policy no longer allows a new one.
func (i *Intake) held(load string, k request.Kind) bool {
	h, ok := i.o.Loop.(interface {
		Held(name string, kind request.Kind) bool
	})
	return ok && h.Held(load, k)
}

// Attach gives the intake its connection.
func (i *Intake) Attach(c Conn) {
	i.mu.Lock()
	i.conn = c
	i.mu.Unlock()
}

// Offers is which plain controls the load's device announces: a control only
// where the standing policy allows its action.
func (i *Intake) Offers(load string) Offers {
	l, ok := i.load(load)
	if !ok {
		return Offers{}
	}
	// A forced run is offered only where one can be: the policy allows them
	// and the most it allows is at least the lowest power the load runs at
	// (DEC-HA-CARD-AND-ANSWERED-COMMANDS, JRN-OVERRIDE-001.C5).
	return Offers{Stop: l.Policy.StopsAllowed(), ForcedRun: l.Policy.ForcedRunsAllowed() && l.MostForcedW() >= l.FloorW, Target: true}
}

// Answers are the latest answers, newest first, each as the answer topic
// carried it.
func (i *Intake) Answers() []json.RawMessage {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.recent)
}

// MaxTarget is the most a session target may be, in kWh.
func (i *Intake) MaxTarget() float64 { return i.lim.Load().maxTarget }

// State is what the load's plain controls show beyond the decision.
func (i *Intake) State(load string) PanelState {
	i.mu.Lock()
	defer i.mu.Unlock()
	if p := i.panel[load]; p != nil {
		return *p
	}
	return PanelState{}
}

// Receive takes a message from the broker's intake. A retained or redelivered
// one, one whose payload cannot be read or carries no id, and one whose id was
// already accepted in this run, or is still being judged, is ignored: no answer, no change
// (OBL-SAFETY-001.C14). One whose id starts with "press-" is readable but takes
// a reserved id, so it is refused and answered, changing nothing. Anything else is queued for the worker, or, when the
// queue is full, refused with an answer asking the sender to resend. It only
// hands off and returns.
func (i *Intake) Receive(m broker.Message) {
	if m.Replayed {
		return
	}
	if i.o.Policy != nil && m.Topic == i.PolicyTopic() {
		i.receivePolicy(m)
		return
	}
	slug, key, ok := i.route(m.Topic)
	if !ok {
		return
	}
	r := received{at: i.o.Clock.Now(), slug: slug}
	if key == "" {
		var fields map[string]json.RawMessage
		if json.Unmarshal(m.Payload, &fields) != nil || fields == nil {
			return
		}
		var id string
		if json.Unmarshal(fields["id"], &id) != nil || strings.TrimSpace(id) == "" {
			return
		}
		r.id, r.fields = id, fields
		// Those ids answer the plain controls' presses; a command may not take
		// one, so it is refused and answered (with its load and command, which
		// tell it from a press's answer).
		r.reserved = strings.HasPrefix(id, plainIDPrefix)
	} else {
		payload := strings.TrimSpace(string(m.Payload))
		if !validPress(key, payload) {
			return
		}
		r.plain = &plainPress{key: key, payload: payload}
	}
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return
	}
	if r.plain != nil {
		i.plain++
		r.id = plainIDPrefix + strconv.Itoa(i.plain)
	} else {
		// An id is remembered only once its command is accepted (see handle);
		// until it is judged, a repeat of it is the same command in flight.
		if i.seen[r.id] || i.pending[r.id] {
			i.mu.Unlock()
			return
		}
		i.pending[r.id] = true
	}
	if i.waiting() >= maxQueuedReqs {
		r.overflow = true
	}
	i.queue = append(i.queue, r)
	i.mu.Unlock()
	select {
	case i.wake <- struct{}{}:
	default:
	}
}

// receivePolicy takes a change of the standing policy: one whose payload
// cannot be read or carries no id is ignored, as is one whose id was already
// accepted or is being judged, like a request (OBL-SAFETY-001.C14); anything
// else is queued with the requests, so each is judged one at a time in the
// order it was accepted.
func (i *Intake) receivePolicy(m broker.Message) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(m.Payload, &fields) != nil || fields == nil {
		return
	}
	var id string
	if json.Unmarshal(fields["id"], &id) != nil || strings.TrimSpace(id) == "" {
		return
	}
	r := received{at: i.o.Clock.Now(), policy: true, id: id, fields: fields, reserved: strings.HasPrefix(id, plainIDPrefix)}
	i.mu.Lock()
	if i.closed || i.seen[id] || i.pending[id] {
		i.mu.Unlock()
		return
	}
	i.pending[id] = true
	r.overflow = i.waiting() >= maxQueuedReqs
	i.queue = append(i.queue, r)
	i.mu.Unlock()
	select {
	case i.wake <- struct{}{}:
	default:
	}
}

// waiting is how many requests wait for the worker to judge them; one to be
// refused as too many is not counted. The caller holds mu.
func (i *Intake) waiting() int {
	n := 0
	for _, q := range i.queue {
		if !q.overflow {
			n++
		}
	}
	return n
}

// Close stops the intake after the answer it is publishing.
func (i *Intake) Close() {
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return
	}
	i.closed = true
	i.mu.Unlock()
	close(i.stop)
	<-i.done
}

func (i *Intake) work() {
	defer close(i.done)
	for {
		i.mu.Lock()
		var r received
		have := len(i.queue) > 0
		if have {
			r = i.queue[0]
			i.queue = i.queue[1:]
		}
		i.mu.Unlock()
		if !have {
			select {
			case <-i.wake:
				continue
			case <-i.stop:
				return
			}
		}
		select {
		case <-i.stop:
			return
		default:
		}
		i.handle(r)
	}
}

// answer is what a request is answered with.
type answer struct {
	ID       string   `json:"id"`
	Load     string   `json:"load,omitempty"`
	Command  string   `json:"command,omitempty"`
	Accepted bool     `json:"accepted"`
	Reasons  []string `json:"reasons,omitempty"`
	// A preview that was not refused says it was one, in a plain sentence, and
	// what is expected in detail (OBL-USABILITY-001.C3). A refused one is
	// answered as a real refusal is.
	Preview  bool   `json:"preview,omitempty"`
	Words    string `json:"words,omitempty"`
	Expected any    `json:"expected,omitempty"`
}

// handle judges one request, applies it if it is accepted, and publishes its
// answer within the answer time of its arrival. A request that has already
// waited longer than the answer time is not acted on: it is refused, changing
// nothing, with an answer asking the sender to send it again.
func (i *Intake) handle(r received) {
	a := answer{ID: r.id, Load: r.slug}
	var pv judged
	name, known := i.slugs[r.slug]
	if known {
		a.Load = name
	}
	if r.policy {
		a.Load, a.Command = "", "policy change"
	}
	switch {
	case r.overflow:
		a.Reasons = []string{"Too many requests arrived at once. This one was not handled and nothing changed. Send it again."}
	case i.o.Clock.Now().Sub(r.at) > i.o.AnswerTime:
		a.Reasons = []string{fmt.Sprintf("The request was not handled within %s of arriving. Nothing changed. Send it again.", i.o.AnswerTime)}
	case r.policy && r.reserved:
		a.Reasons = []string{reservedWords(r.id)}
	case r.policy:
		var j judged
		j = i.judgePolicy(r.fields)
		a.Reasons, pv = j.reasons, j
	case !known:
		a.Reasons = []string{fmt.Sprintf("There is no load called %q. Use a load's name as the home-automation system shows it.", r.slug)}
	case r.reserved:
		a.Command = readSpec(r.fields).cmd
		a.Reasons = []string{reservedWords(r.id)}
	default:
		var sp spec
		if r.plain != nil {
			sp = i.plainSpec(name, r.plain)
		} else {
			sp = readSpec(r.fields)
		}
		var j judged
		j = i.judge(name, sp)
		a.Command, a.Reasons, pv = j.word, j.reasons, j
	}
	a.Accepted = len(a.Reasons) == 0
	if pv.preview && a.Accepted {
		a.Preview, a.Words, a.Expected = true, pv.words, pv.expected
	}
	if r.plain == nil {
		// The one seam where ids are recorded: an accepted command's id is
		// remembered so it is never acted on twice; a refusal consumes
		// nothing, so a resend under the same id is judged afresh
		// (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
		i.mu.Lock()
		delete(i.pending, r.id)
		if a.Accepted && !pv.preview {
			i.seen[r.id] = true
			i.seenList = append(i.seenList, r.id)
			if len(i.seenList) > maxRemembered {
				delete(i.seen, i.seenList[0])
				i.seenList = i.seenList[1:]
			}
		}
		i.mu.Unlock()
	}
	// A refused valid preview is answered as a real refusal but not recorded as
	// the load's latest answer, a preview changing nothing; a malformed
	// "preview" is a real refusal and is recorded as one
	// (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
	i.publish(a, name, known && !pv.preview, r.at)
}

// judgePolicy judges a change of the standing policy: the whole policy in the
// command is checked by the installation configuration's own checker, naming
// every problem, and only a policy with none is put in force, whole. A refused
// one changes nothing, so the previous policy stays in force
// (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
func (i *Intake) judgePolicy(f map[string]json.RawMessage) judged {
	var reasons []string
	for k := range f {
		if k != "id" && k != "policy" && k != previewKey {
			reasons = append(reasons, fmt.Sprintf("%q is not a field of a policy change. It takes \"id\", \"policy\" and, to preview it, \"preview\".", k))
		}
	}
	slices.Sort(reasons)
	preview, prob := readPreview(f)
	if prob != "" {
		reasons = append(reasons, prob)
	}
	j := judged{preview: preview}
	raw, ok := f["policy"]
	if !ok {
		j.reasons = append(reasons, `"policy" is missing. Give the whole standing policy, as it is published.`)
		return j
	}
	p, probs := i.o.Policy.Check(raw)
	if reasons = append(reasons, probs...); len(reasons) > 0 {
		j.reasons = reasons
		return j
	}
	if preview {
		// A preview stops here: nothing below is reached, so the policy in
		// force, the limits, the document and the loop are as they were.
		if i.o.Policy.Preview == nil {
			j.reasons = []string{"A policy preview is not available here. Nothing was judged or changed."}
			return j
		}
		today := i.o.Policy.Preview(p)
		j.words, j.expected = policyPreview(today, i.o.Clock.Now())
		return j
	}
	doc, _ := json.Marshal(p.Document()) // maps of text and numbers: cannot fail
	i.o.Policy.Apply(p, doc)
	lm := &limits{byLoad: map[string]config.OneOffLimits{}, maxTarget: p.MaxTargetKWh}
	if lm.maxTarget <= 0 {
		lm.maxTarget = demand.DefaultMaxTargetKWh
	}
	for _, l := range i.o.Loads {
		lm.byLoad[l.Name] = p.OneOffOf(l.Name)
	}
	i.lim.Store(lm)
	i.mu.Lock()
	i.polDoc, i.polFrom = policyDocument(p), SourceOwner
	i.mu.Unlock()
	return j
}

// previewKey is the optional field that marks a command as a preview: checked
// and answered as if applied, and changing nothing (OBL-USABILITY-001.C3).
const previewKey = "preview"

// judged is what judging a command gave: the command in words and the reasons
// it was refused, and for a preview, the plain sentence and the expected detail.
type judged struct {
	word     string
	reasons  []string
	preview  bool
	words    string
	expected any
}

// readPreview reads a command's optional "preview": true or false, and
// names it when it is anything else.
func readPreview(f map[string]json.RawMessage) (bool, string) {
	raw, ok := f[previewKey]
	if !ok {
		return false, ""
	}
	switch strings.TrimSpace(string(raw)) {
	case "true":
		return true, ""
	case "false":
		return false, ""
	}
	return false, `"preview" must be true or false.`
}

// publish records the answer as the load's latest and publishes it, giving the
// broker no more than what is left of the answer time.
func (i *Intake) publish(a answer, name string, known bool, at time.Time) {
	if known {
		text := wordsOf(a)
		i.mu.Lock()
		p := i.panel[name]
		p.Answer, p.AnswerFull, p.HaveAnswer = StateWords(text), text, true
		i.mu.Unlock()
	}
	b, _ := json.Marshal(a) // strings, a bool and a list of strings: cannot fail
	i.mu.Lock()
	// Every answer, a refusal, a preview and a press's included, joins the
	// latest answers, so whoever sent it reads it in the home-automation
	// system (REQ-HA-REQUEST-ANSWER-001.C4).
	i.recent = append([]json.RawMessage{b}, i.recent...)
	if len(i.recent) > maxAnswers {
		i.recent = i.recent[:maxAnswers]
	}
	conn := i.conn
	i.mu.Unlock()
	// The latest-answers entity is refreshed before the broker is given the
	// answer, so a broker that holds the message for all the time it is given
	// cannot make the entity late (REQ-HA-REQUEST-ANSWER-001.C3). Changed only
	// hands off.
	if i.o.Changed != nil {
		i.o.Changed()
	}
	if conn != nil {
		wait := i.o.AnswerTime - i.o.Clock.Now().Sub(at)
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		if err := conn.Publish(i.AnswerTopic(), b, false, wait); err != nil && i.o.Log != nil {
			_, _ = fmt.Fprintf(i.o.Log, "cannot publish the answer to request %s: %v\n", a.ID, err)
		}
	}
}

func wordsOf(a answer) string {
	what := a.Command
	if what == "" {
		what = "request"
	}
	if a.Accepted {
		return "Accepted: " + what
	}
	return "Refused. " + plain.Sentences(a.Reasons...)
}

// spec is a request as it was asked, from a command or a plain control.
type spec struct {
	cmd, what, by                                              string
	hasBy                                                      bool
	preview                                                    bool
	kwh, levelPct, startPct, capKWh, power, minutes, energyKWh *float64
	// probs are the fields that could not be read, each in words.
	probs []string
}

// fieldsOf are the fields each command takes besides id and command.
var fieldsOf = map[string][]string{
	"stop":       nil,
	"withdraw":   {"request"},
	"target":     {"kwh", "level_percent", "start_percent", "capacity_kwh", "by"},
	"forced_run": {"power_w", "minutes", "energy_kwh"},
}

// readSpec reads a command's fields, naming each one that is of the wrong
// kind and each one the command does not take.
func readSpec(f map[string]json.RawMessage) spec {
	var sp spec
	text := func(key string) (string, bool) {
		raw, ok := f[key]
		if !ok {
			return "", false
		}
		var v string
		if json.Unmarshal(raw, &v) != nil {
			sp.probs = append(sp.probs, fmt.Sprintf("%q must be text.", key))
			return "", false
		}
		return v, true
	}
	num := func(key string) *float64 {
		raw, ok := f[key]
		if !ok {
			return nil
		}
		var v float64
		if json.Unmarshal(raw, &v) != nil {
			sp.probs = append(sp.probs, fmt.Sprintf("%q must be a number.", key))
			return nil
		}
		return &v
	}
	preview, prob := readPreview(f)
	sp.preview = preview
	// A command refused for its name still reports a malformed preview, so the
	// sender corrects both in one try.
	badPreview := func() {
		if prob != "" {
			sp.probs = append(sp.probs, prob)
		}
	}
	cmd, ok := text("command")
	if !ok && len(f["command"]) == 0 {
		sp.probs = append(sp.probs, `"command" is missing. It is one of target, forced_run, stop or withdraw.`)
		badPreview()
		return sp
	}
	allowed, known := fieldsOf[cmd]
	if !known {
		if ok {
			sp.probs = append(sp.probs, fmt.Sprintf("%q is not a command. It is one of target, forced_run, stop or withdraw.", cmd))
		}
		badPreview()
		return sp
	}
	sp.cmd = cmd
	for k := range f {
		if k != "id" && k != "command" && k != previewKey && !slices.Contains(allowed, k) {
			sp.probs = append(sp.probs, fmt.Sprintf("%q is not a field of a %s command.", k, cmd))
		}
	}
	slices.Sort(sp.probs)
	if prob != "" {
		sp.probs = append(sp.probs, prob)
	}
	switch cmd {
	case "withdraw":
		sp.what, _ = text("request")
	case "target":
		sp.kwh, sp.levelPct, sp.startPct, sp.capKWh = num("kwh"), num("level_percent"), num("start_percent"), num("capacity_kwh")
		sp.by, sp.hasBy = text("by")
	case "forced_run":
		sp.power, sp.minutes, sp.energyKWh = num("power_w"), num("minutes"), num("energy_kwh")
	}
	return sp
}

// plainSpec is the command a press of a plain control stands for.
func (i *Intake) plainSpec(name string, p *plainPress) spec {
	on := p.payload == "ON"
	num, _ := strconv.ParseFloat(p.payload, 64)
	switch p.key {
	case keyStop:
		if on {
			return spec{cmd: "stop"}
		}
		return spec{cmd: "withdraw", what: "stop"}
	case keyForced:
		if !on {
			return spec{cmd: "withdraw", what: "forced_run"}
		}
		i.mu.Lock()
		have, minutes := i.panel[name].HaveMinutes, i.panel[name].Minutes
		i.mu.Unlock()
		if !have {
			return spec{cmd: "refuse", probs: []string{"Set the minutes for the forced run first, then turn it on."}}
		}
		l, _ := i.load(name)
		w := l.MostForcedW()
		return spec{cmd: "forced_run", power: &w, minutes: &minutes}
	case keyMinutes:
		return spec{cmd: "minutes", minutes: &num}
	default:
		return spec{cmd: "target", kwh: &num}
	}
}

// validPress is whether the payload of a plain control is one it takes.
func validPress(key, payload string) bool {
	if key == keyStop || key == keyForced {
		return payload == "ON" || payload == "OFF"
	}
	v, err := strconv.ParseFloat(payload, 64)
	return err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

var kinds = map[string]request.Kind{"stop": request.Stop, "forced_run": request.Forced, "target": request.Goal}

// judge judges a request of the load against the installation configuration
// and the standing policy together with the request rules, collecting every
// problem, and hands it to the loop only if none was found, so a refused
// request changes nothing and nothing is adjusted to fit
// (REQ-HA-REQUEST-ANSWER-001.C1, REQ-HA-REQUEST-ANSWER-001.C2). It gives the
// request in words and the reasons it was refused.
func (i *Intake) judge(name string, sp spec) judged {
	l, _ := i.load(name)
	reasons := append([]string(nil), sp.probs...)
	j := judged{preview: sp.preview}
	refuse := func(word string, rs []string) judged { j.word, j.reasons = word, rs; return j }
	if sp.cmd == "refuse" {
		return refuse("forced run", reasons)
	}
	if sp.cmd == "minutes" {
		m := *sp.minutes
		if !(m > 0) || m > MaxForcedMinutes {
			return refuse("the minutes of the next forced run", append(reasons, minutesWords(m)))
		}
		i.mu.Lock()
		i.panel[name].Minutes, i.panel[name].HaveMinutes = m, true
		i.mu.Unlock()
		return refuse(fmt.Sprintf("the next forced run is for %s minutes", num(m)), nil)
	}
	word := strings.ReplaceAll(sp.cmd, "_", " ")
	if sp.cmd == "withdraw" {
		kind, ok := kinds[sp.what]
		if !ok {
			return refuse("withdraw", append(reasons, `"request" must say what to withdraw. It is one of stop, forced_run or target.`))
		}
		if len(reasons) > 0 {
			return refuse("withdraw", reasons)
		}
		what := strings.ReplaceAll(sp.what, "_", " ")
		if sp.preview {
			p, err := i.o.Loop.PreviewWithdraw(name, kind)
			if err != nil {
				return refuse("withdraw", problems(err))
			}
			j.word = "withdrawal of the " + what
			j.words, j.expected = i.expectation(p)
			return j
		}
		if err := i.o.Loop.Withdraw(name, kind); err != nil {
			return refuse("withdraw", problems(err))
		}
		return refuse("withdrawal of the "+what, nil)
	}
	kind, ok := kinds[sp.cmd]
	if !ok {
		return refuse(word, reasons)
	}
	req := request.Request{Kind: kind}
	typed := len(reasons) > 0
	switch kind {
	case request.Stop:
		if !l.Policy.StopsAllowed() {
			reasons = append(reasons, fmt.Sprintf("Stop requests are not allowed for %s.", name))
		}
	case request.Forced:
		if !l.Policy.ForcedRunsAllowed() {
			reasons = append(reasons, fmt.Sprintf("Forced runs are not allowed for %s.", name))
		}
		reasons = append(reasons, i.forcedProblems(l, sp, &req)...)
	case request.Goal:
		reasons = append(reasons, i.targetProblems(name, sp, &req)...)
	}
	if !typed {
		for _, pr := range problems(i.o.Loop.CheckRequest(name, req)) {
			// A target with no energy has always been refused for its amount
			// above (every branch of targetProblems gives a reason when the
			// amount is missing, both or out of range), so the request rules'
			// "no energy" is the same problem said twice, never a distinct one.
			if len(reasons) > 0 && kind == request.Goal && pr == plain.Sentence(request.ErrNoEnergy.Error()) {
				continue
			}
			reasons = append(reasons, pr)
		}
	}
	if len(reasons) > 0 {
		return refuse(word, reasons)
	}
	if sp.preview {
		// A preview stops here: it asks the loop what the request would do and
		// reaches nothing that records, remembers or applies.
		p, err := i.o.Loop.PreviewRequest(name, req)
		if err != nil {
			return refuse(word, problems(err))
		}
		j.word = word
		j.words, j.expected = i.expectation(p)
		return j
	}
	if err := i.o.Loop.Request(name, req); err != nil {
		return refuse(word, problems(err))
	}
	if kind == request.Goal && sp.kwh != nil {
		i.mu.Lock()
		i.panel[name].TargetKWh, i.panel[name].HaveTarget = *sp.kwh, true
		i.mu.Unlock()
	}
	return refuse(word, nil)
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// minutesWords is the refusal of a forced run's minutes out of range.
func minutesWords(m float64) string {
	return fmt.Sprintf("Forced run minutes %s are out of range. They must be above 0 and at most %d.", num(m), MaxForcedMinutes)
}

// reservedWords is the refusal of a command whose id the plain controls'
// answers use.
func reservedWords(id string) string {
	return fmt.Sprintf("The id %q is reserved for the plain controls, as it starts with %q. Send the command again with another id.", id, plainIDPrefix)
}

// forcedProblems reads a forced run's power and bound into req and names what
// is wrong with them against the load's limits and the policy's (JRN-OVERRIDE-001.C4,
// JRN-OVERRIDE-001.C6, REQ-HA-REQUEST-ANSWER-001.C1).
func (i *Intake) forcedProblems(l RequestLoad, sp spec, req *request.Request) (out []string) {
	if sp.power == nil {
		out = append(out, fmt.Sprintf("No power was given. Give the power the %s is to run at.", l.Name))
	} else {
		req.W = *sp.power
		most := l.MostForcedW()
		switch {
		case req.W <= 0:
			out = append(out, fmt.Sprintf("Forced run power %s is not above 0 W.", watt(req.W)))
		case req.W > most:
			out = append(out, fmt.Sprintf("Forced run power %s is above the %s's %s limit.", watt(req.W), l.Name, watt(most)))
		case req.W < l.FloorW:
			out = append(out, fmt.Sprintf("Forced run power %s is below the %s's lowest running power of %s.", watt(req.W), l.Name, watt(l.FloorW)))
		}
	}
	if sp.minutes != nil {
		if m := *sp.minutes; !(m > 0) || m > MaxForcedMinutes {
			out = append(out, minutesWords(m))
		} else {
			req.For = time.Duration(m * float64(time.Minute))
		}
	}
	if sp.energyKWh != nil {
		if e := *sp.energyKWh; !(e > 0) || e > i.MaxTarget() {
			out = append(out, fmt.Sprintf("Forced run energy %s kWh is out of range. It must be above 0 and at most %s kWh.", num(e), num(i.MaxTarget())))
		} else {
			req.EnergyWh = e * 1000
		}
	}
	return out
}

// targetProblems reads a target into req: an amount of energy, or a level
// with the value it starts from, and an optional deadline.
func (i *Intake) targetProblems(name string, sp spec, req *request.Request) (out []string) {
	switch {
	case sp.kwh != nil && sp.levelPct != nil:
		out = append(out, `Give the target as "kwh" or as "level_percent", not both.`)
	case sp.kwh != nil:
		if e := *sp.kwh; !(e > 0) || e > i.MaxTarget() {
			out = append(out, fmt.Sprintf("Target %s kWh is out of range. It must be above 0 and at most %s kWh.", num(e), num(i.MaxTarget())))
		} else {
			req.WantWh = e * 1000
		}
	case sp.levelPct != nil:
		if sp.startPct == nil {
			out = append(out, `"start_percent" is missing. A level target needs the level it starts from.`)
		} else {
			req.WantLevel = &request.Level{Start: *sp.startPct, Goal: *sp.levelPct}
			if sp.capKWh != nil {
				req.WantLevel.CapacityWh = *sp.capKWh * 1000
			}
		}
	default:
		out = append(out, fmt.Sprintf("No target amount was given. Give the energy or the charge level the %s is to reach.", name))
	}
	if sp.levelPct == nil && (sp.startPct != nil || sp.capKWh != nil) {
		out = append(out, `"start_percent" and "capacity_kwh" are only for a level target.`)
	}
	if sp.hasBy {
		t, err := time.Parse(time.RFC3339, sp.by)
		if err != nil {
			out = append(out, fmt.Sprintf(`"by" %q is not a time. Write it as an RFC 3339 date and time with its offset.`, sp.by))
		} else {
			req.By = t
		}
	}
	return out
}

// problems splits a joined error into its problems, each a sentence for the
// household: an error value is lower-case and unpunctuated, and reads here
// with its first letter capitalised and a full stop (OBL-USABILITY-001.C1).
func problems(err error) []string {
	if err == nil {
		return nil
	}
	var out []string
	var walk func(error)
	walk = func(e error) {
		if j, ok := e.(interface{ Unwrap() []error }); ok {
			for _, x := range j.Unwrap() {
				walk(x)
			}
			return
		}
		out = append(out, plain.Sentence(e.Error()))
	}
	walk(err)
	return out
}
