// solcharge card: the site and every load at a glance, and each role's common actions close at hand.
// One dependency-free module with no build step. It reads only the entities solcharge announces by
// discovery and acts only by solcharge's documented commands (docs/MQTT.md): a load's command is written
// into that load's "Request command" entity, which any Home Assistant user may set; a standing-policy
// change is published through Home Assistant's MQTT publish action, which only an administrator may use.
// Every action is previewed, then confirmed, and its answer is read from the site's "Latest answers"
// entity and shown where the action was taken (DEC-HA-CARD-AND-ANSWERED-COMMANDS, OBL-USABILITY-001.C3).
//
//   type: custom:solcharge-card
//   base_topic: solcharge   # optional, as home_automation.base_topic
//   node_id: solcharge      # optional, as home_automation.node_id

// The entities the card reads, by the name solcharge announces each with (docs/MQTT.md).
const SITE = {
  solar: "Solar generation",
  grid: "Grid power",
  surplus: "Surplus",
  alerts: "Alerts",
  history: "Alert history",
  policy: "Standing policy",
  plan: "Standing policy and today's plan",
  answers: "Latest answers",
  mode: "Run mode",
  zone: "Time zone",
};
// The site entities a site may not announce, by key: a site with no solar measurement has no "Solar generation",
// and only a simulated run has a "Run mode". A missing one is left out of the card, never shown as missing.
const OPTIONAL = ["solar", "mode"]; // REQ-SITE-MEASUREMENTS-001, REQ-LIVE-SIMULATION-001.C7
const LOAD = {
  state: "State",
  reason: "Reason",
  draw: "Draw",
  demand: "Demand",
  target: "Target",
  progress: "Progress",
  deadline: "Deadline",
  expected: "Expected completion",
  expectation: "Expectation",
  grid: "Grid import needed",
  overdue: "Overdue",
  alerts: "Alerts",
  sessions: "Recent sessions",
  solar: "Solar today",
  intended: "Intended import today",
  other: "Other load-caused import today",
  solarTotal: "Solar total",
  intendedTotal: "Intended import total",
  otherTotal: "Other load-caused import total",
  outcome: "Latest deadline outcome",
  stop: "Stop",
  forced: "Forced run",
  command: "Request command",
};
// The command topic the card publishes to, below the base topic, and the only fields a command may carry.
// A load's command goes through its "Request command" entity, on that load's command topic.
// A load's command and the standing policy each have their own way in (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
const TOPICS = {
  policy: "/site/policy/command",
};
const FIELDS = ["id", "command", "kwh", "by", "power_w", "minutes", "energy_kwh", "request", "preview", "policy"];
const COMMANDS = ["target", "forced_run", "stop", "withdraw"];

// A value in one of these states is never shown as current (OBL-USABILITY-001.C5).
const GONE = new Set(["unavailable", "unknown"]);
// How long an action waits before the card says it has had no reply (OBL-USABILITY-001.C4).
const WAIT_MS = 15000;
// The most characters Home Assistant lets a text entity take, where the entity does not say.
// A longer command is refused by the card in plain words (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
const MAX_TEXT = 255;
// The command each load form's fields build, by field: an edit to one withdraws only that command's preview
// (OBL-USABILITY-001.C3).
const BUILDS = { kwh: "target", by: "target", minutes: "forced_run", energy: "forced_run", kw: "forced_run", end: "forced_run" };
// What can end a press on the card. A release's click may come after it (a touch), or never (released elsewhere), so
// a release waits this long for one (DEC-CARD-REDRAW-WAITS-FOR-THE-PERSON).
const PRESS_ENDS = ["pointerup", "pointercancel", "contextmenu", "click"];
const CLICK_MS = 500;
// The duration a forced run's field shows until the person types in it (JRN-OVERRIDE-001.C6).
const FORCED_MINUTES = 60;

class SolchargeCard extends HTMLElement {
  setConfig(config) {
    this._cfg = { base_topic: "solcharge", node_id: "solcharge", ...(config || {}) };
    this._open = null; // the slug of the load whose actions are open
    this._form = {}; // what has been typed, by field
    this._acts = {}; // the action under way, by place ("site", or "load:<slug>"): {step, kind, slug, fields, id, answer, at}
    this._dialog = null; // the policy editor: {items, joins}
    this._history = false;
    this._plan = false;
    if (!this.shadowRoot) this.attachShadow({ mode: "open" }).addEventListener("pointerdown", (ev) => this._press(ev.target));
  }

  set hass(hass) {
    this._hass = hass;
    this._settle();
    this._redraw();
  }

  getCardSize() {
    return 4 + this._loads().length * 2;
  }

  static getStubConfig() {
    return {};
  }

  // ---- finding entities ----

  _devices() {
    return Object.values((this._hass && this._hass.devices) || {});
  }

  // The site is its announced device (DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION).
  _site() {
    const node = this._cfg.node_id;
    return this._devices().find((d) => (d.identifiers || []).some((i) => i[0] === "mqtt" && i[1] === node));
  }

  // A simulated run's " (simulated)" suffix marks the run (REQ-LIVE-SIMULATION-001.C7) and is no part of the name the
  // standing policy knows a load by (JRN-OVERRIDE-001.C4).
  _loads() {
    const site = this._site();
    if (!site) return [];
    const prefix = this._cfg.node_id + "_";
    // Only a simulated run has a "Run mode", and it announces each load's device with " (simulated)" after the name.
    const simulated = this._entity(site, SITE.mode) !== null;
    const out = [];
    for (const d of this._devices()) {
      if (d.via_device_id !== site.id) continue;
      const id = (d.identifiers || []).find((i) => i[0] === "mqtt" && i[1].startsWith(prefix));
      if (id) out.push({ dev: d, slug: id[1].slice(prefix.length), name: d.name_by_user || d.name, configured: simulated ? d.name.replace(/ \(simulated\)$/, "") : d.name });
    }
    return out.sort((a, b) => a.name.localeCompare(b.name));
  }

  // _entity is the state of the device's entity with exactly the announced name: null when it is missing.
  // Only the exact name matches, so one name never stands in for another ("Target" is not "Session target")
  // (DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION).
  _entity(dev, name) {
    if (!dev) return null;
    for (const e of Object.values(this._hass.entities || {})) {
      if (e.device_id === dev.id && e.name === name) return this._hass.states[e.entity_id] || null;
    }
    return null;
  }

  // ---- acting ----

  // _command is the "Request command" entity of the load with the slug: null when it is missing. It is how any user
  // acts on a load (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
  _command(slug) {
    const l = this._loads().find((x) => x.slug === slug);
    return l ? this._entity(l.dev, LOAD.command) : null;
  }

  // _send sends a command for the load with the slug (none for the policy) and tracks it at its place: a load's
  // through its "Request command" entity, the standing policy through the MQTT publish action. A load's command
  // longer than its entity takes is not sent, and the card says so. Nor is a target with a ready-by time while the
  // site's time zone is not known, on its preview or on its confirm.
  // A preview is the same command, asking to change nothing (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
  _send(slug, kind, fields, preview) {
    const place = kind === "policy" ? "site" : loadPlace(slug);
    if (fields.command === "target" && "by" in fields && !this._zone()) {
      this._acts[place] = { step: "no-zone", kind, slug, at: Date.now() };
      return this._render();
    }
    const body = { id: "card-" + Date.now().toString(36) + "-" + Math.random().toString(36).slice(2, 7), ...fields };
    if (preview) body.preview = true;
    for (const k of Object.keys(body)) if (!FIELDS.includes(k)) throw new Error("not a command field: " + k);
    if (body.command && !COMMANDS.includes(body.command)) throw new Error("not a command: " + body.command);
    const payload = JSON.stringify(body);
    const act = { step: preview ? "preview" : "sent", kind, slug, fields, id: body.id, at: Date.now() };
    if (kind === "policy") {
      const topic = this._cfg.base_topic + TOPICS.policy;
      this._hass.callService("mqtt", "publish", { topic, payload });
    } else {
      const cmd = this._command(slug);
      // Nothing is sent to a load that cannot be reached (REQ-HA-UNAVAILABLE-001.C2).
      if (!reachable(cmd)) return this._render();
      if (tooLong(payload, cmd.attributes.max)) {
        this._acts[place] = { ...act, step: "long" };
        return this._render();
      }
      this._hass.callService("text", "set_value", { entity_id: cmd.entity_id, value: payload });
    }
    this._acts[place] = act;
    setTimeout(() => this._redraw(), WAIT_MS + 100);
    this._render();
  }

  // _admin is whether the person using the card may change the standing policy: only a Home Assistant
  // administrator may use the MQTT publish action (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
  _admin() {
    return !!(this._hass && this._hass.user && this._hass.user.is_admin);
  }

  // _settle matches each action under way with its answer from the answers entity.
  // An answer is matched to its command by the sender's id and read only from the answers entity
  // (DEC-HA-CARD-AND-ANSWERED-COMMANDS, REQ-HA-REQUEST-ANSWER-001.C4).
  _settle() {
    const ans = this._entity(this._site(), SITE.answers);
    const list = (ans && !GONE.has(ans.state) && ans.attributes.answers) || [];
    for (const a of Object.values(this._acts)) {
      if (a.answer || a.step === "idle") continue;
      const got = list.find((x) => x.id === a.id);
      if (got) a.answer = got;
    }
  }

  // Only a confirmation sends what was previewed to be applied (OBL-USABILITY-001.C3).
  _confirm(place) {
    const a = this._acts[place];
    if (a) this._send(a.slug, a.kind, a.fields, false);
  }

  // Cancelling a preview sends nothing: nothing changes without a confirmation (OBL-USABILITY-001.C3).
  _cancel(place) {
    delete this._acts[place];
    if (place === "site") this._dialog = null;
    this._render();
  }

  // _withdraw drops the preview pending at the place, if it is one of the command (none for the policy), because what
  // it was built from is being edited. Only its block is replaced, so a field being typed in is left as it is.
  // What is confirmed is what was previewed: an edit drops the preview (OBL-USABILITY-001.C3).
  _withdraw(place, command) {
    const a = this._acts[place];
    if (!a || a.step !== "preview" || a.fields.command !== command) return;
    delete this._acts[place];
    const el = [...this.shadowRoot.querySelectorAll("[data-answer]")].find((x) => x.dataset.answer === place);
    if (!el) return;
    // The policy editor is centred and scrolls, so a shorter foot would move the field: it keeps its height until the
    // next full redraw. A load's block sits below its fields and moves none of them.
    if (place === "site") {
      const height = el.getBoundingClientRect().height;
      el.innerHTML = `<div class="foot" style="min-height:${height}px">${this._dialogEndHtml()}</div>`;
    } else el.innerHTML = `${this._actHtml(place, false)}`;
    this._wire(el);
  }

  // _edited withdraws the preview built from the field: the policy's for a share, else that of the command it builds
  // (OBL-USABILITY-001.C3).
  _edited(el) {
    if (el.dataset.share !== undefined) return this._withdraw("site");
    const name = el.dataset.field;
    const dot = name.lastIndexOf(".");
    this._form[name] = el.value;
    this._withdraw(loadPlace(name.slice(0, dot)), BUILDS[name.slice(dot + 1)]);
  }

  // ---- drawing ----

  // _redraw is every redraw the person did not cause. It never takes a control from under them: it waits while a field
  // has focus or a press is under way, and is drawn once both are over (DEC-CARD-REDRAW-WAITS-FOR-THE-PERSON).
  _redraw() {
    const a = this.shadowRoot.activeElement;
    this._deferred = !!this._pressed || (!!a && (a.tagName === "INPUT" || a.tagName === "SELECT"));
    if (!this._deferred) this._render();
  }

  // _press holds redraws from a press on the card until the click it makes has been handled, however it ends
  // (DEC-CARD-REDRAW-WAITS-FOR-THE-PERSON).
  _press(el) {
    this._lift();
    let timer;
    const ended = (ev) => {
      clearTimeout(timer);
      timer = setTimeout(() => {
        this._lift();
        if (this._deferred) this._redraw();
      }, ev.type === "pointerup" ? CLICK_MS : 0);
    };
    const drop = () => {
      clearTimeout(timer);
      PRESS_ENDS.forEach((t) => window.removeEventListener(t, ended, true));
    };
    PRESS_ENDS.forEach((t) => window.addEventListener(t, ended, true));
    this._pressed = { el, drop };
  }

  // A press that is over no longer holds a redraw back (DEC-CARD-REDRAW-WAITS-FOR-THE-PERSON).
  _lift() {
    if (this._pressed) this._pressed.drop();
    this._pressed = null;
  }

  _render() {
    this._deferred = false;
    this._lift(); // what was pressed is replaced
    if (!this._hass || !this._cfg) return;
    const site = this._site();
    const root = this.shadowRoot;
    if (!site) {
      root.innerHTML = `${STYLE}<ha-card><div class="empty">No solcharge site "${esc(this._cfg.node_id)}" found</div></ha-card>`;
      return;
    }
    const loads = this._loads();
    // A forced run's power, left untouched, is shown as the policy's limit: a new limit changes the request on screen.
    // A typed or cleared power stands, whatever the limit does (OBL-USABILITY-001.C3).
    for (const { slug: s } of loads) {
      const a = this._acts[loadPlace(s)];
      if (a && a.fields && a.fields.power_w !== this._forcedPower(s)) this._withdraw(loadPlace(s), "forced_run");
    }
    root.innerHTML = `${STYLE}<ha-card>
      ${this._siteHtml(site)}
      <div class="loads">${loads.map((l) => this._loadHtml(l)).join("") || `<div class="empty">No loads</div>`}</div>
    </ha-card>${this._dialog ? this._dialogHtml() : ""}`;
    this._wire(root);
  }

  _siteHtml(site) {
    const v = (n) => this._entity(site, n);
    const mode = v(SITE.mode);
    const alerts = v(SITE.alerts);
    const history = v(SITE.history);
    const plan = v(SITE.plan);
    // Active alerts, and the cleared ones with when they cleared, stay apart (REQ-HA-ALERTS-001.C2,
    // REQ-HA-ALERTS-001.C3). A value that is not current reads as missing or unavailable (OBL-USABILITY-001.C5,
    // REQ-HA-SITE-VIEW-001.C1).
    const active = (alerts && !GONE.has(alerts.state) && alerts.attributes.alerts) || [];
    const past = (history && !GONE.has(history.state) && history.attributes.alerts) || [];
    const demands = (plan && !GONE.has(plan.state) && plan.attributes.demands) || [];
    const zone = this._zone();
    // A simulated run says so (REQ-LIVE-SIMULATION-001.C7); the plan says what the standing policy will do
    // today (JRN-SET-POLICY-001.C6); only an administrator is offered the policy editor, and anyone else is told
    // why (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
    return `<div class="site">
      <div class="head"><span class="title">Home</span>${mode && !GONE.has(mode.state) ? `<span class="chip sim">Simulated</span>` : ""}</div>
      <div class="stats">
        ${v(SITE.solar) === null ? "" : stat("Solar", v(SITE.solar), kw)}
        ${gridStat(v(SITE.grid))}
        ${stat("Surplus", v(SITE.surplus), kw, true)}
      </div>
      ${alerts === null || GONE.has(alerts.state) ? `<div class="row muted">Alerts ${shown(alerts)}</div>` : ""}
      ${active.map((a) => `<div class="alert">${prose(a.words)}</div>`).join("")}
      <div class="row">
        ${planLink(plan, demands)}
        ${this._admin() ? `<button class="pill" data-act="edit" ${this._policyDoc() ? "" : "disabled"}>Standing policy</button>` : ""}
      </div>
      ${this._plan ? `<div class="plan">${demands.map((d) => planRow(`${d.load} · ${d.demand}`, d.share_group ? planShare(demands, d) : null, d)).join("") || `<div class="muted">Nothing planned today</div>`}</div>` : ""}
      ${this._admin() ? "" : `<div class="row muted">Only a Home Assistant administrator can change the standing policy.</div>`}
      ${this._actHtml("site", false)}
      ${past.length ? `<button class="link small" data-act="history">${this._history ? "Hide alert history" : `Alert history (${past.length})`}</button>` : ""}
      ${this._history ? past.map((a) => `<div class="past"><span>${prose((a.load && !String(a.words).startsWith(a.load) ? a.load + ": " : "") + (a.words ?? ""))}</span><span class="muted">cleared${when(a.cleared, zone) ? " " + esc(when(a.cleared, zone)) : ""}</span></div>`).join("") : ""}
    </div>`;
  }

  // Each load shows its state, draw and reason in words (JRN-REVIEW-ENERGY-001.C1).
  _loadHtml(l) {
    const v = (n) => this._entity(l.dev, n);
    const st = v(LOAD.state);
    const reason = v(LOAD.reason);
    const prog = v(LOAD.progress);
    const alerts = v(LOAD.alerts);
    const active = (alerts && !GONE.has(alerts.state) && alerts.attributes.alerts) || [];
    const open = this._open === l.slug;
    const pct = prog && !GONE.has(prog.state) ? Math.max(0, Math.min(100, Number(prog.state))) : null;
    const state = st && !GONE.has(st.state) ? st.state : shown(st);
    const lost = !st || GONE.has(st.state);
    const line = pct !== null ? progressLine(v, pct, this._zone()) : null;
    return `<div class="load ${open ? "open" : ""}">
      <button class="lrow" data-act="toggle" data-load="${esc(l.slug)}" aria-expanded="${open}">
        <span class="lname">${esc(l.name)}</span>
        <span class="chip st-${slug(state)}">${esc(state)}</span>
        <span class="draw">${has(v(LOAD.draw)) ? esc(kw(v(LOAD.draw).state)) : `<span class="muted">–</span>`}</span>
      </button>
      ${has(reason) ? `<div class="reason">${prose(reason.attributes.reason || reason.state)}</div>` : lost ? "" : `<div class="reason muted">Reason ${shown(reason)}</div>`}
      ${line ? `<div class="bar"><div style="width:${pct}%"></div></div><div class="sub ${line.bad ? "bad" : ""}">${line.text}</div>` : ""}
      ${active.map((a) => `<div class="alert">${prose(a.words)}</div>`).join("")}
      ${open ? this._detailHtml(l, v) : ""}
    </div>`;
  }

  _detailHtml(l, v) {
    const sessions = v(LOAD.sessions);
    const list = (has(sessions) && sessions.attributes.sessions) || [];
    const last = list[list.length - 1];
    const stop = v(LOAD.stop);
    const forced = v(LOAD.forced);
    const lim = this._oneOff(l.slug);
    const f = (k, d = "") => esc(this._form[l.slug + "." + k] ?? d);
    // The demand says where it comes from (REQ-HA-LOAD-PROGRESS-001.C1), the energy is split by class
    // (JRN-REVIEW-ENERGY-001.C2) and the sessions and deadline outcomes are read back (JRN-SESSION-TARGET-001.C3,
    // REQ-DEADLINE-OUTCOME-001.C1). The actions sit in the load's own view (OBL-USABILITY-001.C6), and a forced
    // run and a stop are offered only where the standing policy allows them (DEF-STANDING-POLICY). One already in
    // force outlasts a policy that stops allowing it, so the control that ends it stays (JRN-OVERRIDE-001.C5).
    const stopHeld = stop && stop.state === "on";
    const forcedHeld = forced && forced.state === "on";
    const target = v(LOAD.target);
    const targetHeld = target && !GONE.has(target.state);
    const cmd = v(LOAD.command);
    return `<div class="detail">
      <div class="facts">
        ${fact("Demand", v(LOAD.demand))}
        ${used("Used today", [v(LOAD.solar), v(LOAD.intended), v(LOAD.other)])}
        ${used("Used in total", [v(LOAD.solarTotal), v(LOAD.intendedTotal), v(LOAD.otherTotal)])}
        ${!has(sessions) ? fact("Last session", sessions) : last ? `<div><span class="k">${last.current ? "This session" : "Last session"}</span><span>${kwh(last.energy_wh)}${last.current ? " so far" : ""}${Number.isFinite(Number(last.solar_share_pct)) ? `, ${Math.round(Number(last.solar_share_pct))}% from solar` : ""}</span></div>` : ""}
        ${outcomeFact(v(LOAD.outcome))}
      </div>
      ${!reachable(cmd) ? `<div class="row muted">Requests ${shown(cmd)}</div>` : `<div class="acts">
        <div class="act">
          <div class="ah"><span class="k">Session target</span>${targetHeld ? `<button class="link small" data-act="clear-target" data-load="${esc(l.slug)}">Clear target</button>` : ""}</div>
          <div class="ctrls">
            ${unitInput(l.slug + ".kwh", f("kwh"), "kWh", 'min="0.1" step="0.1" inputmode="decimal"')}
            <label class="in by"><span>ready by</span><input type="time" data-field="${esc(l.slug)}.by" value="${f("by")}" aria-label="ready by"></label>
            <button class="pill" data-act="target" data-load="${esc(l.slug)}">Set</button>
          </div>
        </div>
        ${lim.forced || forcedHeld ? `<div class="act">
          <span class="k">Forced run</span>
          <div class="ctrls">
          ${forcedHeld ? `<button class="pill" data-act="end-forced" data-load="${esc(l.slug)}">Cancel forced run</button>` : `
            ${this._form[l.slug + ".end"] === "energy" ? endInput(l.slug, true, f("energy")) : endInput(l.slug, false, f("minutes", FORCED_MINUTES))}
            ${unitInput(l.slug + ".kw", f("kw", lim.maxW ? lim.maxW / 1000 : ""), "kW", 'min="0.1" step="0.1" inputmode="decimal"', "at")}
            <button class="pill" data-act="forced" data-load="${esc(l.slug)}">Start</button>`}
          </div>
        </div>` : ""}
        ${lim.stop || stopHeld ? `<div class="act">
          <div class="ctrls">
            <button class="pill ${stopHeld ? "" : "warn"}" data-act="${stopHeld ? "end-stop" : "stop"}" data-load="${esc(l.slug)}">${stopHeld ? "Resume" : "Stop"}</button>
          </div>
        </div>` : ""}
      </div>`}
      <div data-answer="${esc(loadPlace(l.slug))}">${this._actHtml(loadPlace(l.slug), false)}</div>
    </div>`;
  }

  // _actHtml is an action's preview, confirmation and answer, shown where it was taken.
  // An accepted or refused action is answered where it was taken, each reason given (OBL-USABILITY-001.C4,
  // REQ-HA-REQUEST-ANSWER-001.C1), and a preview shows the expected effect before Confirm (OBL-USABILITY-001.C3).
  _actHtml(place, inDialog) {
    const a = this._acts[place];
    if (!a || (place === "site" && !inDialog && this._dialog)) return "";
    if (a.step === "long") {
      return `<div class="answer bad">This request is too long for Home Assistant to send, so it was not sent.
        <button class="pill quiet" data-act="cancel" data-place="${esc(place)}">OK</button></div>`;
    }
    if (a.step === "no-energy") {
      return `<div class="answer bad">A forced run for energy needs an amount above 0 kWh, so it was not sent.
        <button class="pill quiet" data-act="cancel" data-place="${esc(place)}">OK</button></div>`;
    }
    if (a.step === "no-zone") {
      return `<div class="answer bad">The site's time zone is not available, so a ready-by time cannot be used. The target was not sent.
        <button class="pill quiet" data-act="cancel" data-place="${esc(place)}">OK</button></div>`;
    }
    const ans = this._entity(this._site(), SITE.answers);
    if (!a.answer) {
      const late = !ans || GONE.has(ans.state) || Date.now() - a.at > WAIT_MS;
      return `<div class="answer ${late ? "bad" : "muted"}">${late ? "No reply from solcharge. Is it running?" : "Waiting for solcharge…"}${late ? ` <button class="pill quiet" data-act="cancel" data-place="${esc(place)}">OK</button>` : ""}</div>`;
    }
    const r = a.answer;
    if (!r.accepted) {
      return `<div class="answer bad"><b>Refused:</b><ul>${(r.reasons || []).map((x) => `<li>${prose(x)}</li>`).join("")}</ul>
        <button class="pill quiet" data-act="cancel" data-place="${esc(place)}">OK</button></div>`;
    }
    if (r.preview) {
      const today = a.kind === "policy" && r.expected && r.expected.today;
      return `<div class="answer"><div>${prose(r.words)}</div>${today ? previewPlan(a.fields.policy.priority || [], today.demands || []) : ""}
        <div class="row end"><button class="pill quiet" data-act="cancel" data-place="${esc(place)}">Cancel</button>
        <button class="pill" data-act="confirm" data-place="${esc(place)}">Confirm</button></div></div>`;
    }
    return `<div class="answer good row"><span>${esc(done(a))}</span>
      <button class="pill quiet" data-act="cancel" data-place="${esc(place)}">OK</button></div>`;
  }

  // ---- the standing policy ----

  // The standing policy is read from the one place it is published whole (JRN-SET-POLICY-001.C5); one that is not current
  // is not shown as current (OBL-USABILITY-001.C5).
  _policyDoc() {
    const p = this._entity(this._site(), SITE.policy);
    return p && !GONE.has(p.state) && p.attributes.policy ? p.attributes.policy : null;
  }

  // _oneOff is the load's own one-off limits: the standing policy's entry for its configured name, exactly, whatever a
  // person has renamed its device. A load with no entry has none, and never another load's (JRN-OVERRIDE-001.C4,
  // DEF-STANDING-POLICY).
  _oneOff(slugName) {
    const doc = this._policyDoc() || {};
    const load = this._loads().find((x) => x.slug === slugName) || {};
    const o = (doc.one_off_requests || []).find((x) => x.load === load.configured) || {};
    return { stop: o.stops_allowed !== false, forced: o.forced_runs_allowed !== false, maxW: o.forced_run_max_w };
  }

  // _forcedPower is the power, in W, the load's forced-run power field stands for: the limit it shows while untouched,
  // none once the person has cleared it (none is filled in for them), else what they typed (OBL-USABILITY-001.C3).
  _forcedPower(slugName) {
    const typed = this._form[slugName + ".kw"];
    if (typed === undefined) return this._oneOff(slugName).maxW;
    return typed === "" ? undefined : Math.round(Number(typed) * 1000);
  }

  // _forcedMinutes is the duration the load's forced-run field stands for: the 60 minutes it shows while untouched,
  // none once the person has cleared it, else what they typed (OBL-USABILITY-001.C3).
  _forcedMinutes(slugName) {
    const typed = this._form[slugName + ".minutes"];
    if (typed === undefined) return FORCED_MINUTES;
    return typed === "" ? undefined : Number(typed);
  }

  // _zone is the site's time zone as the site announces it, in which the card shows and takes every time: "" while it
  // is missing, unavailable or not a zone this browser knows (OBL-USABILITY-001.C1).
  _zone() {
    const e = this._entity(this._site(), SITE.zone);
    return has(e) && knownZone(e.state) ? e.state : "";
  }

  // Only an administrator edits the standing policy (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
  _openEditor() {
    const doc = this._policyDoc();
    if (!doc || !this._admin()) return;
    this._dialog = editorOf(doc.priority || []);
    delete this._acts.site;
    this._render();
  }

  // The one ordered list the editor saves (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
  _priority() {
    const { items, joins, opened } = this._dialog;
    return priorityOf(items, joins, opened);
  }

  // _groups is each share group of the dialog, as the indices of its members
  // (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
  _groups() {
    return runs(this._dialog.joins).filter((g) => g.length > 1);
  }

  // _regroup gives each share group that is new or changed since before equal shares; an unchanged group keeps its own
  // (JRN-SET-POLICY-001.C8).
  _regroup(before) {
    const items = this._dialog.items;
    const key = (ms) => ms.map((m) => items.indexOf(m)).join(",");
    const kept = new Set(before.map(key));
    for (const g of this._groups()) {
      if (kept.has(key(g.map((i) => items[i])))) continue;
      const ps = apportion(g.map(() => 1), 100);
      g.forEach((i, k) => setShare(items[i], ps[k]));
    }
  }

  _dialogHtml() {
    const { items } = this._dialog;
    // The one ordered list with share groups and weights, the battery in it
    // (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS, JRN-SET-POLICY-001.C8).
    const groups = this._groups();
    const groupOf = (i) => groups.find((g) => g.includes(i));
    const joins = this._dialog.joins;
    const label = (m) => (m.battery ? batteryLabel(m.battery) : `${m.load} · ${m.demand}`);
    const row = (m, i) => `<div class="mem">
          <span class="pn">${esc(label(m))}</span>
          ${groupOf(i) ? `<label class="in pct"><input type="number" min="1" max="${101 - groupOf(i).length}" step="1" inputmode="numeric" data-share="${i}" value="${esc(shareOf(m))}" aria-label="Share of the surplus, percent"><span>%</span></label>` : ""}
          <span class="ctl">
            <button class="icon" data-act="up" data-i="${i}" ${i === 0 ? "disabled" : ""} aria-label="Move up">↑</button>
            <button class="icon" data-act="down" data-i="${i}" ${i === items.length - 1 ? "disabled" : ""} aria-label="Move down">↓</button>
          </span></div>`;
    const join = (i) => `<button class="join ${joins[i] ? "on" : ""}" data-act="join" data-i="${i}" aria-pressed="${joins[i]}">${joins[i] ? "in share group" : "join share group"}</button>`;
    let list = "";
    items.forEach((m, i) => {
      if (i === 0 || !joins[i - 1]) list += `<li class="blk ${groupOf(i) ? "grp" : ""}">`;
      list += row(m, i);
      if (i === items.length - 1) list += `</li>`;
      else if (joins[i]) list += join(i);
      else list += `</li><li class="gap">${join(i)}</li>`;
    });
    return `<div class="scrim" data-act="close-dialog"></div>
    <div class="dialog" role="dialog" aria-label="Standing policy">
      <div class="head"><span class="title">Standing policy</span><button class="icon" data-act="close-dialog" aria-label="Close">✕</button></div>
      <div class="sub muted">Priority list: top goes first. A share group splits the surplus by its percents.</div>
      <ol class="prio">${list}</ol>
      <div class="foot" data-answer="site">${this._dialogEndHtml()}</div>
    </div>`;
  }

  // _dialogEndHtml is the foot of the policy editor: the action under way, or Cancel and Save while there is none. Save
  // previews before anything is changed (OBL-USABILITY-001.C3).
  _dialogEndHtml() {
    if (this._acts.site) return this._actHtml("site", true);
    return `<div class="row end"><button class="pill quiet" data-act="close-dialog">Cancel</button><button class="pill" data-act="save">Save</button></div>`;
  }

  // The owner orders the demands (JRN-SET-POLICY-001.C8); a moved one leaves its share group
  // (DEC-CARD-SHARE-GROUP-EDITING).
  _move(i, d) {
    const { items, joins } = this._dialog;
    const j = i + d;
    if (j < 0 || j >= items.length) return;
    // A moved demand leaves its share group.
    if (i > 0) joins[i - 1] = false;
    joins[i] = false;
    [items[i], items[j]] = [items[j], items[i]];
    if (j > 0) joins[j - 1] = false;
    joins[j] = false;
  }

  // ---- events ----

  _wire(root) {
    root.querySelectorAll("[data-field],[data-share]").forEach((el) => {
      // Any edit, a part-typed one included, drops the preview built from it (OBL-USABILITY-001.C3).
      el.addEventListener("input", () => this._edited(el));
      // A time typed in part leaves the value empty and makes no input event. A field is drawn whole, so one that is
      // incomplete has been edited since. The key's release can land elsewhere, so leaving the field counts too.
      ["keyup", "blur"].forEach((t) => el.addEventListener(t, () => el.validity.badInput && this._edited(el)));
    });
    // A forced run is ended by a duration or an amount of energy (JRN-OVERRIDE-001.C6).
    // Choosing the forced run's end redraws its field in the chosen unit, ready to type in.
    root.querySelectorAll("select[data-field]").forEach((el) =>
      el.addEventListener("change", () => {
        this._form[el.dataset.field] = el.value;
        this._render();
        const amount = this.shadowRoot.querySelector(`input[data-field="${el.dataset.field.replace(/\.end$/, "")}.${el.value}"]`);
        if (amount) amount.focus();
      }),
    );
    root.querySelectorAll("[data-field],[data-share]").forEach((el) =>
      el.addEventListener("blur", () => {
        // A list that opened over the page can keep the release of the press that opened it. A redraw that waited on
        // the field is drawn once it is left (DEC-CARD-REDRAW-WAITS-FOR-THE-PERSON).
        if (this._pressed && this._pressed.el === el) this._lift();
        // By then the next field has focus, if the person went to one.
        setTimeout(() => this._deferred && this._redraw(), 0);
      }),
    );
    root.querySelectorAll("[data-share]").forEach((el) => {
      const i = Number(el.dataset.share);
      const others = () => this._groups().find((g) => g.includes(i)).filter((k) => k !== i);
      // The others' shares as editing began: each keystroke rescales from these, so the ratio among them holds
      // (JRN-SET-POLICY-001.C8, DEC-CARD-SHARE-GROUP-EDITING).
      let from = null;
      el.addEventListener("focus", () => (from = others().map((k) => shareOf(this._dialog.items[k]))));
      el.addEventListener("input", () => {
        if (el.value === "" || !Number.isFinite(Number(el.value))) return;
        const ks = others();
        from = from || ks.map((k) => shareOf(this._dialog.items[k]));
        const mine = Math.min(100 - ks.length, Math.max(1, Math.round(Number(el.value))));
        setShare(this._dialog.items[i], mine);
        const ps = apportion(from, 100 - mine);
        ks.forEach((k, n) => {
          setShare(this._dialog.items[k], ps[n]);
          const o = root.querySelector(`[data-share="${k}"]`);
          if (o) o.value = ps[n];
        });
      });
      el.addEventListener("change", () => {
        el.value = shareOf(this._dialog.items[i]);
        from = null;
      });
    });
    root.querySelectorAll("[data-act]").forEach((el) => el.addEventListener("click", (ev) => this._act(el.dataset, ev)));
  }

  _act(d, ev) {
    const load = d.load;
    const form = (k) => this._form[load + "." + k];
    const num = (k) => (form(k) === undefined || form(k) === "" ? undefined : Number(form(k)));
    switch (d.act) {
      case "toggle":
        this._open = this._open === load ? null : load;
        break;
      case "plan":
        this._plan = !this._plan;
        break;
      case "history":
        this._history = !this._history;
        break;
      case "edit":
        return this._openEditor();
      case "close-dialog":
        this._dialog = null;
        delete this._acts.site;
        break;
      case "up":
      case "down": {
        const before = this._groups().map((g) => g.map((i) => this._dialog.items[i]));
        this._move(Number(d.i), d.act === "up" ? -1 : 1);
        this._regroup(before);
        this._withdraw("site");
        break;
      }
      case "join": {
        const before = this._groups().map((g) => g.map((i) => this._dialog.items[i]));
        this._dialog.joins[Number(d.i)] = !this._dialog.joins[Number(d.i)];
        this._regroup(before);
        this._withdraw("site");
        break;
      }
      // The policy is replaced whole, and previewed first (DEC-HA-CARD-AND-ANSWERED-COMMANDS,
      // OBL-USABILITY-001.C3).
      case "save": {
        const doc = { ...this._policyDoc(), priority: this._priority() };
        return this._send(null, "policy", { policy: doc }, true);
      }
      // A time of day means the next time the clock shows it (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
      case "target": {
        const f = { command: "target", kwh: num("kwh") };
        if (form("by")) {
          // Null where the zone is not known: _send refuses it.
          const zone = this._zone();
          f.by = zone ? nextAt(form("by"), new Date(), zone) : null;
        }
        return this._send(load, "load", f, true);
      }
      case "clear-target":
        return this._send(load, "load", { command: "withdraw", request: "target" }, true);
      case "forced": {
        // A forced run ends after a duration or once an amount of energy is delivered, whichever is chosen, never both
        // (JRN-OVERRIDE-001.C6).
        // An amount that is missing, not a number or not above 0 is refused here and not sent; its upper bound is the
        // program's to judge (OBL-USABILITY-001.C4).
        const energy = form("end") === "energy";
        if (energy && !(num("energy") > 0)) {
          this._acts[loadPlace(load)] = { step: "no-energy", kind: "load", slug: load, at: Date.now() };
          break;
        }
        const end = energy ? { energy_kwh: num("energy") } : { minutes: this._forcedMinutes(load) };
        return this._send(load, "load", { command: "forced_run", ...end, power_w: this._forcedPower(load) }, true);
      }
      // The household member can cancel a forced run (JRN-OVERRIDE-001.C5).
      case "end-forced":
        return this._send(load, "load", { command: "withdraw", request: "forced_run" }, true);
      // A stop holds the load off until the session ends or it is withdrawn (JRN-SESSION-TARGET-001.C4,
      // DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN).
      case "stop":
        return this._send(load, "load", { command: "stop" }, true);
      case "end-stop":
        return this._send(load, "load", { command: "withdraw", request: "stop" }, true);
      case "confirm":
        return this._confirm(d.place);
      case "cancel":
        return this._cancel(d.place);
    }
    ev.stopPropagation();
    this._render();
  }
}

// ---- helpers ----

function esc(s) {
  return String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
}
// LONG is the length, in characters, past which a sentence of the program's is also broken at each "; " and at
// each ": " that follows a clause of three words or more (a short label such as "Held off:" keeps its line)
// (DEC-CARD-SHOWS-SENTENCES-ONE-PER-LINE).
const LONG = 60;
// sentences is text from the program as short lines: one per sentence, and a long sentence broken at its clauses,
// each starting with a capital and ending with a full stop. Only line breaks, the first letter and the final
// stop change; every word and figure stays as the program wrote it. Times ("07:00") never break.
// Sentences are shown one per line (DEC-CARD-SHOWS-SENTENCES-ONE-PER-LINE).
function sentences(text) {
  const out = [];
  for (const s of String(text ?? "").replace(/([.!?…])\s+/g, "$1\n").split("\n")) {
    const t = s.trim();
    if (!t) continue;
    for (const p of t.length > LONG ? t.split(/;\s+/).flatMap(clauses) : [t]) {
      let l = p.trim().replace(/[,;:]$/, "");
      if (!l) continue;
      if (/^[a-z]/.test(l)) l = l[0].toUpperCase() + l.slice(1);
      out.push(/[.!?…]$/.test(l) ? l : l + ".");
    }
  }
  return out;
}
// clauses breaks a long sentence at each ": " that follows three words or more, never rewording it
// (DEC-CARD-SHOWS-SENTENCES-ONE-PER-LINE).
function clauses(s) {
  const out = [];
  let cur = "";
  for (const piece of s.split(/:\s+/)) {
    if (cur && cur.trim().split(/\s+/).length >= 3) {
      out.push(cur);
      cur = piece;
    } else cur = cur ? cur + ": " + piece : piece;
  }
  if (cur) out.push(cur);
  return out;
}
// prose is text from the program, escaped, one short line per sentence or clause: every place the card shows the
// program's own words (previews, refusals' reasons, alerts, load reasons, today's plan) shows them through it.
// Sentences are shown one per line (DEC-CARD-SHOWS-SENTENCES-ONE-PER-LINE).
function prose(text) {
  return sentences(text).map((l) => `<span class="ln">${esc(l)}</span>`).join("");
}
// loadPlace keys a load's action under way, prefixed so no load's name can collide with the site's place.
function loadPlace(slug) {
  return "load:" + slug;
}

function slug(s) {
  return String(s ?? "").toLowerCase().replace(/[^a-z0-9]+/g, "_").replace(/^_|_$/g, "");
}
// shown is how a value that cannot be shown as current reads: missing or unavailable, never its last value
// (OBL-USABILITY-001.C5).
function shown(e) {
  return e === null || e === undefined ? "missing" : "unavailable";
}
function kw(w) {
  const n = Number(w);
  return Math.abs(n) >= 1000 ? (n / 1000).toFixed(1) + " kW" : n.toFixed(0) + " W";
}
function kwh(wh) {
  return (Number(wh) / 1000).toFixed(1) + " kWh";
}
// A value that is not current is never shown as one (OBL-USABILITY-001.C5).
function val(e, fmt) {
  return e && !GONE.has(e.state) ? esc(fmt(e.state)) : `<span class="muted">${shown(e)}</span>`;
}
// editorOf is the policy editor's state for a priority list: one row per entry, each joined to the next while they
// share a group. Each share group shows its members' shares of the surplus in whole percent: the weights,
// normalised (JRN-SET-POLICY-001.C8). What each entry was as the editor opened is kept, so a share group left as it
// was goes out as it was.
function editorOf(priority) {
  const items = [];
  const joins = [];
  for (const e of priority) {
    const members = e.group ? e.group : [e];
    members.forEach((m, i) => {
      items.push(JSON.parse(JSON.stringify(m)));
      joins.push(!!e.group && i < members.length - 1);
    });
  }
  const opened = new Map();
  runs(joins).forEach((g, block) => g.forEach((i) => opened.set(items[i], { entry: JSON.parse(JSON.stringify(items[i])), at: i, block, size: g.length })));
  for (const g of runs(joins).filter((g) => g.length > 1)) {
    const ps = apportion(g.map((i) => shareOf(items[i]) ?? 1), 100);
    g.forEach((i, k) => setShare(items[i], ps[k]));
  }
  items.forEach((m) => (opened.get(m).share = shareOf(m)));
  return { items, joins, opened };
}
// runs is the dialog's entries in their blocks, as lists of indices: an entry joined to the next shares its block,
// so a block of two or more is a share group and a block of one stands alone
// (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
function runs(joins) {
  const out = [];
  for (let i = 0; i < joins.length; ) {
    let j = i;
    while (j < joins.length - 1 && joins[j]) j++;
    out.push(Array.from({ length: j - i + 1 }, (_, k) => i + k));
    i = j + 1;
  }
  return out;
}
// priorityOf is the priority list the dialog sends. An entry standing alone carries no weight. A share group whose
// members, order and percents are as they were when the editor opened goes out exactly as it was (its own weights,
// or none); any other share group is sent with the percents its fields show as its weights, the saved order kept
// (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS).
function priorityOf(items, joins, opened) {
  const copy = (m) => JSON.parse(JSON.stringify(m));
  const out = [];
  for (const g of runs(joins)) {
    const ms = g.map((i) => items[i]);
    if (ms.length === 1) {
      const m = copy(ms[0]);
      if (m.battery) delete m.battery.weight;
      else delete m.weight;
      out.push(m);
      continue;
    }
    const was = ms.map((m) => opened && opened.get(m));
    // As opened: the same members of one block, all of it, in their order, each at the percent it opened with.
    const asOpened = was.every((w, k) => w && w.block === was[0].block && w.at === was[0].at + k && w.share === shareOf(ms[k])) && was[0].size === ms.length;
    out.push({ group: asOpened ? was.map((w) => copy(w.entry)) : ms.map((m) => { const c = copy(m); setShare(c, shareOf(m) ?? 1); return c; }) });
  }
  return out;
}
// apportion splits total into whole numbers in proportion to ws, each at least 1, summing to exactly total
// (largest remainder; a tie goes to the earlier). These are a share group's shares of the surplus
// (JRN-SET-POLICY-001.C8, DEC-CARD-SHARE-GROUP-EDITING).
function apportion(ws, total) {
  const sum = ws.reduce((a, b) => a + b, 0);
  const raw = ws.map((w) => (sum > 0 ? (total * w) / sum : total / ws.length));
  const out = raw.map(Math.floor);
  let left = total - out.reduce((a, b) => a + b, 0);
  raw
    .map((r, i) => [r - out[i], i])
    .sort((a, b) => b[0] - a[0] || a[1] - b[1])
    .slice(0, left)
    .forEach(([, i]) => out[i]++);
  // No member drops to 0: it takes 1 from the biggest.
  for (let i = 0; i < out.length; i++) {
    if (out[i] < 1) {
      const big = out.indexOf(Math.max(...out));
      out[big] -= 1 - out[i];
      out[i] = 1;
    }
  }
  return out;
}
// shareOf and setShare read and write a priority entry's weight, a battery's included.
function shareOf(m) {
  return m.battery ? m.battery.weight : m.weight;
}
function setShare(m, w) {
  if (m.battery) m.battery.weight = w;
  else m.weight = w;
}
// planShare is a shared demand's share of the surplus in today's plan, as " 67%", or nothing when the plan cannot tell
// (JRN-SET-POLICY-001.C8).
function planShare(demands, d) {
  const g = demands.filter((x) => x.share_group === d.share_group);
  const ws = g.map((x) => (x.weight === undefined || x.weight === null ? 1 : Number(x.weight)));
  if (g.length < 2 || ws.some((w) => !Number.isFinite(w) || w <= 0)) return "";
  return " " + apportion(ws, 100)[g.indexOf(d)] + "%";
}
// planRow is one row of a day's plan: its name, its share of the surplus where it is in a share group (null where it is
// not) and, for a demand, what it does today, in red when that is a miss.
// A demand the plan expects to miss, or that has missed, is marked (JRN-SET-POLICY-001.C6).
function planRow(name, share, d) {
  const missed = d && (d.verdict === "expected to miss" || d.verdict === "missed");
  return `<div class="pd"><span class="pn">${esc(name)}${share === null ? "" : ` <span class="chip">share group${share}</span>`}</span>${d ? `<span class="pt ${missed ? "bad" : ""}">${prose(d.today)}</span>` : ""}</div>`;
}
// previewPlan is what a policy change is expected to do today, before it is confirmed: a row for each entry of the
// priority list it sends, in that order (OBL-USABILITY-001.C3). The program's plan lists the demands only, so the battery's place, charge
// level and share come from the list itself, and a share group's percents count the battery.
function previewPlan(priority, demands) {
  const rows = priority.flatMap((e) => {
    const members = e.group || [e];
    const shares = e.group ? apportion(members.map((m) => shareOf(m) ?? 1), 100) : [];
    return members.map((m, i) => {
      const share = e.group ? ` ${shares[i]}%` : null;
      if (m.battery) return planRow(batteryLabel(m.battery), share);
      return planRow(`${m.load} · ${m.demand}`, share, demands.find((d) => d.load === m.load && d.demand === m.demand) || {});
    });
  });
  return `<div class="plan">${rows.join("")}</div>`;
}
function unitInput(field, value, unit, attrs, before = "") {
  return `<label class="in">${before ? `<span class="pre">${before}</span>` : ""}<input type="number" ${attrs} data-field="${esc(field)}" value="${value}" aria-label="${unit}"><span>${unit}</span></label>`;
}
// endInput is a forced run's end: one field, a duration in minutes or an amount of energy in kWh, with its unit chosen
// beside it.
// A forced run is started for a duration or an amount of energy (JRN-OVERRIDE-001.C6).
function endInput(load, energy, value) {
  const attrs = energy ? 'min="0.1" step="0.1" inputmode="decimal"' : 'min="1" max="10080" step="1" inputmode="numeric"';
  return `<label class="in"><span class="pre">for</span><input type="number" ${attrs} data-field="${esc(load)}.${energy ? "energy" : "minutes"}" value="${value}" aria-label="${energy ? "kWh" : "min"}"><select class="unit" data-field="${esc(load)}.end" aria-label="Forced run ends after">
    <option value="minutes" ${energy ? "" : "selected"}>min</option><option value="energy" ${energy ? "selected" : ""}>kWh</option></select></label>`;
}
function stat(label, e, fmt, main) {
  return `<div class="stat ${main ? "main" : ""}"><span class="k">${label}</span><span class="v">${val(e, fmt)}</span></div>`;
}
// A value that is not current reads as unavailable or missing (OBL-USABILITY-001.C5).
function fact(label, e, fmt = (x) => x) {
  if (e && e.state === "none") return "";
  return `<div><span class="k">${label}</span><span>${val(e, fmt)}</span></div>`;
}
// used is a load's energy from its solar, intended import and other import entities: the sum, with the share from
// solar (JRN-REVIEW-ENERGY-001.C2). Any one of the three unavailable or missing shows the whole as unavailable,
// never a partial figure (OBL-USABILITY-001.C5).
function used(label, split) {
  const energy = split.every(has) ? split.reduce((s, e) => s + Number(e.state), 0) : null;
  const solarShare = energy ? Math.round((100 * Number(split[0].state)) / energy) : null;
  return `<div><span class="k">${label}</span><span>${energy === null ? `<span class="muted">unavailable</span>` : kwh(energy) + (solarShare !== null ? `, ${solarShare}% from solar` : "")}</span></div>`;
}
// outcomeFact is the load's latest deadline outcome: met, stopped or missed, with how far short it fell. A load with no
// deadline outcome yet shows nothing; an unavailable one shows as unavailable (REQ-DEADLINE-OUTCOME-001.C1,
// OBL-USABILITY-001.C5).
function outcomeFact(e) {
  if (e && e.state === "none") return "";
  if (!has(e)) return fact("Last deadline", e);
  const list = (e.attributes && e.attributes.outcomes) || [];
  const last = list[list.length - 1];
  const short = last && Number(last.shortfall_wh) >= 50 ? `, ${kwh(last.shortfall_wh)} short` : "";
  const text = e.state === "met" ? "Met" : e.state === "stopped" ? "Stopped" + short : e.state === "missed" ? "Missed" + short : e.state;
  return `<div><span class="k">Last deadline</span><span class="${e.state === "missed" ? "bad" : ""}">${esc(text)}</span></div>`;
}
// knownZone is whether the browser can tell the time of a time zone database name.
function knownZone(zone) {
  try {
    new Intl.DateTimeFormat("en-GB", { timeZone: zone });
    return true;
  } catch {
    return false;
  }
}
// wallAt is what the zone's clock shows at the instant, as the instant that shows the same in UTC.
function wallAt(t, zone) {
  const p = {};
  const f = new Intl.DateTimeFormat("en-GB", { timeZone: zone, hourCycle: "h23", year: "numeric", month: "numeric", day: "numeric", hour: "numeric", minute: "numeric", second: "numeric" });
  for (const x of f.formatToParts(t)) p[x.type] = Number(x.value);
  return Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute, p.second);
}
// when is a time as the site's clock shows it, with the day where it is not today there: nothing with no site zone,
// since a time in any other zone would read as the site's (OBL-USABILITY-001.C1).
function when(t, zone) {
  const d = new Date(t);
  if (!zone || isNaN(d)) return "";
  const day = (x) => Math.floor(wallAt(x, zone) / 86400000);
  const today = day(new Date()) === day(d);
  return d.toLocaleString([], { timeZone: zone, ...(today ? {} : { weekday: "short" }), hour: "2-digit", minute: "2-digit" });
}
// timeAt is the instant the zone's clock shows the wall time (given as if in UTC): its last occurrence where the clock
// shows it twice, and the first instant after the gap where the clock skips it, as the program reads a deadline
// (DEC-WINDOW-EDGE-IN-CHANGED-HOUR).
function timeAt(wall, zone) {
  const offset = (t) => wallAt(t, zone) - t;
  const tries = [wall - offset(wall - 86400000), wall - offset(wall + 86400000)];
  const shows = tries.filter((t) => wallAt(t, zone) === wall);
  if (shows.length) return Math.max(...shows);
  let [before, after] = [Math.min(...tries), Math.max(...tries)];
  const late = offset(after);
  while (after - before > 60000) {
    const mid = before + Math.floor((after - before) / 120000) * 60000;
    if (offset(mid) === late) after = mid;
    else before = mid;
  }
  return after;
}
// nextAt is the next time the site's clock shows hh:mm after now, as a command's deadline is written: the site's
// time with the site's offset (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
function nextAt(hhmm, now, zone) {
  const [h, m] = hhmm.split(":").map(Number);
  const today = new Date(wallAt(now, zone));
  const on = (days) => timeAt(Date.UTC(today.getUTCFullYear(), today.getUTCMonth(), today.getUTCDate() + days, h, m), zone);
  let days = 0;
  while (on(days) <= now.getTime()) days++;
  const t = on(days);
  const wall = wallAt(t, zone);
  const p = (n) => String(Math.floor(Math.abs(n))).padStart(2, "0");
  const off = (wall - t) / 60000;
  return `${new Date(wall).toISOString().slice(0, 19)}${off >= 0 ? "+" : "-"}${p(off / 60)}:${p(off % 60)}`;
}
// Only a current value is used as one (OBL-USABILITY-001.C5).
function has(e) {
  return !!e && !GONE.has(e.state);
}
// reachable is whether a command entity can be set: it holds no value of its own, so only missing or
// unavailable stops it ("unknown" is how it reads before anything was written into it)
// (REQ-HA-UNAVAILABLE-001.C2).
function reachable(e) {
  return !!e && e.state !== "unavailable";
}
// tooLong is whether a command is longer than a text entity takes: its max, in characters, or Home Assistant's
// (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
function tooLong(payload, max) {
  const n = Number(max) > 0 ? Number(max) : MAX_TEXT;
  return [...payload].length > n;
}
// gridStat names the grid's direction rather than signing it: the reading is positive for import.
// Grid power is said in the site's terms (OBL-USABILITY-001.C1).
function gridStat(e) {
  if (!has(e)) return stat("Grid", e, kw);
  const n = Number(e.state);
  const label = n > 0 ? "Importing" : n < 0 ? "Exporting" : "Grid";
  return `<div class="stat"><span class="k">${label}</span><span class="v">${esc(kw(Math.abs(n)))}</span></div>`;
}
// planLink is today's plan in a few words: on track, how many demands are expected to miss, or, with none expected to
// miss, how many have a finish not yet known. A demand whose finish is not yet known is neither off track nor on track,
// so the plan is called on track only when every judged demand is expected to be met
// (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED).
function planLink(plan, demands) {
  if (!has(plan)) return `<button class="link" data-act="plan">Today's plan <span class="muted">${shown(plan)}</span></button>`;
  const judged = demands.filter((d) => d.verdict && !d.outcome);
  const miss = judged.filter((d) => d.verdict === "expected to miss").length;
  const unknown = judged.filter((d) => d.verdict === "finish not yet known").length;
  const words = !judged.length ? "" : miss ? `<span class="bad">${miss} off track</span>` : unknown ? `finish of ${unknown} not yet known` : "on track";
  return `<button class="link" data-act="plan">Today's plan${words ? ": " + words : ""}</button>`;
}
// progressLine is how far a load is toward its target, whether it will get there in time, and whether that needs
// grid import now. While the finish is not yet known it says it is working out the finish time, neither late nor on
// time, and is not shown as bad (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED). It shows the expected
// completion (REQ-HA-LOAD-PROGRESS-001.C2), overdue (REQ-HA-LOAD-PROGRESS-001.C4) and the need for grid
// import (JRN-SESSION-TARGET-001.C5).
function progressLine(v, pct, zone) {
  const dl = v(LOAD.deadline);
  const ex = v(LOAD.expectation);
  const exp = v(LOAD.expected);
  const od = v(LOAD.overdue);
  const gr = v(LOAD.grid);
  let text = `${pct.toFixed(0)}% of ${val(v(LOAD.target), kwh)}` + (has(dl) && when(dl.state, zone) ? ` by ${esc(when(dl.state, zone))}` : "");
  const about = has(exp) && when(exp.state, zone) ? `done about ${esc(when(exp.state, zone))}` : "";
  const grid = gr && gr.state === "on" ? "grid now" : "";
  const e = has(ex) ? ex.state : "";
  let how = [grid, about].filter(Boolean).join(", ");
  let bad = false;
  if (od && od.state === "on") [how, bad] = [["overdue", grid, about].filter(Boolean).join(", "), true];
  else if (e === "will miss its deadline") [how, bad] = [["late", grid, about].filter(Boolean).join(", "), true];
  else if (e === "expected by its deadline") how = ["on time", grid, about].filter(Boolean).join(", ");
  else if (e === "finish not yet known") how = ["working out finish time", grid].filter(Boolean).join(", ");
  else if (e === "not expected") [how, bad] = [["not expected to finish", grid].filter(Boolean).join(", "), has(dl)];
  return { text: text + (how ? " · " + how : ""), bad };
}
// batteryLabel names the site battery's priority entry, with the charge it is kept to when that is one level
// (DEC-BATTERY-THRESHOLD-ON-LIST-ENTRY).
function batteryLabel(b) {
  const t = b.threshold || [];
  return t.length === 1 && t[0].state_of_charge !== undefined ? `Home battery · charging to ${t[0].state_of_charge}%` : "Home battery";
}
// done is what an accepted action did, in the card's own words for the button that sent it (OBL-USABILITY-001.C4).
function done(a) {
  if (a.kind === "policy") return "Standing policy saved.";
  const f = a.fields;
  if (f.command === "withdraw") return { target: "Target cleared.", forced_run: "Forced run cancelled.", stop: "Resumed." }[f.request] || "Done.";
  return { target: "Target set.", forced_run: "Forced run started.", stop: "Stopped." }[f.command] || "Done.";
}

const STYLE = `<style>
  :host { display: block; max-width: 640px; }
  ha-card { padding: 16px; color: var(--primary-text-color); }
  .title { font-size: 1.1em; font-weight: 500; }
  .head { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 8px; }
  .muted { color: var(--secondary-text-color); }
  .ln { display: block; overflow-wrap: anywhere; }
  .stats { display: grid; grid-auto-flow: column; grid-auto-columns: minmax(0, 1fr); gap: 8px; }
  .stat { display: flex; flex-direction: column; padding: 8px 10px; border-radius: 10px; background: var(--secondary-background-color, rgba(127,127,127,.08)); min-width: 0; }
  .stat .v { font-size: 1.25em; font-weight: 500; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .stat.main .v { color: var(--success-color, #2e7d32); }
  .k { color: var(--secondary-text-color); font-size: .85em; }
  .row { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-top: 10px; }
  .row.end { justify-content: flex-end; }
  .alert { margin-top: 8px; padding: 6px 10px; border-left: 3px solid var(--error-color, #c62828); background: rgba(198,40,40,.08); border-radius: 4px; font-size: .9em; }
  .past { display: flex; justify-content: space-between; gap: 8px; font-size: .85em; padding: 4px 0; border-bottom: 1px solid var(--divider-color); }
  .plan { margin-top: 6px; }
  .pd { display: flex; flex-direction: column; padding: 6px 0; border-bottom: 1px solid var(--divider-color); font-size: .9em; }
  .pn { font-weight: 500; overflow-wrap: anywhere; }
  .pt { color: var(--secondary-text-color); }
  .pt.bad { color: var(--error-color, #c62828); }
  .loads { margin-top: 12px; border-top: 1px solid var(--divider-color); }
  .load { padding: 10px 0; border-bottom: 1px solid var(--divider-color); }
  .load:last-child { border-bottom: none; }
  .lrow { all: unset; box-sizing: border-box; cursor: pointer; display: grid; grid-template-columns: 1fr auto auto; align-items: center; gap: 10px; width: 100%; }
  .lrow:focus-visible { outline: 2px solid var(--primary-color); border-radius: 6px; }
  .lname { font-weight: 500; font-size: 1.05em; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .draw { font-variant-numeric: tabular-nums; min-width: 4.5em; text-align: right; }
  .reason { font-size: .9em; margin-top: 2px; color: var(--secondary-text-color); display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
  .open .reason { display: block; }
  .chip { font-size: .75em; padding: 2px 8px; border-radius: 999px; background: var(--secondary-background-color, rgba(127,127,127,.12)); white-space: nowrap; }
  .chip.sim { background: var(--warning-color, #f9a825); color: #000; }
  .st-running { background: var(--success-color, #2e7d32); color: #fff; }
  .st-held, .st-off { background: var(--secondary-background-color, rgba(127,127,127,.15)); }
  .st-faulted, .st-not_responding { background: var(--error-color, #c62828); color: #fff; }
  .st-reached { background: var(--primary-color); color: var(--text-primary-color, #fff); }
  .bar { height: 6px; border-radius: 3px; background: var(--divider-color); margin-top: 8px; overflow: hidden; }
  .bar > div { height: 100%; background: var(--primary-color); }
  .sub { font-size: .85em; color: var(--secondary-text-color); margin-top: 4px; }
  .sub.bad { color: var(--error-color, #c62828); }
  .detail { margin-top: 10px; }
  .facts { display: grid; grid-template-columns: repeat(auto-fill, minmax(140px, 1fr)); gap: 6px 12px; font-size: .9em; }
  .facts > div { display: flex; flex-direction: column; min-width: 0; }
  .acts { margin-top: 12px; display: flex; flex-direction: column; gap: 8px; }
  .act { display: flex; flex-direction: column; gap: 4px; }
  .ctrls { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
  input { font: inherit; color: var(--primary-text-color); background: var(--card-background-color, transparent); border: 1px solid var(--divider-color); border-radius: 8px; padding: 6px 8px; min-width: 0; color-scheme: light dark; }
  .in { display: inline-flex; align-items: center; border: 1px solid var(--divider-color); border-radius: 8px; padding-right: 8px; background: var(--card-background-color, transparent); }
  .in input { border: none; width: 3.4em; background: transparent; }
  .in span { color: var(--secondary-text-color); font-size: .85em; }
  .in.pct input { width: 2.6em; text-align: right; }
  .in .pre { padding-left: 8px; }
  .in select.unit { font: inherit; font-size: .85em; color: var(--primary-color); background: transparent; border: none; padding: 4px 0; margin-right: -4px; cursor: pointer; color-scheme: light dark; }
  .in select.unit:focus-visible { outline: 2px solid var(--primary-color); border-radius: 4px; }
  .in.by { padding: 0 0 0 8px; }
  .in.by input { width: auto; }
  .ah { display: flex; justify-content: space-between; align-items: baseline; }
  .ah .link.small { margin-top: 0; }
  button { font: inherit; cursor: pointer; }
  button[disabled] { opacity: .4; cursor: default; }
  .pill { white-space: nowrap; border: none; border-radius: 999px; padding: 6px 14px; background: var(--primary-color); color: var(--text-primary-color, #fff); }
  .pill.quiet { background: transparent; color: var(--primary-color); border: 1px solid var(--divider-color); }
  .pill.warn { background: var(--error-color, #c62828); }
  .link { border: none; background: none; padding: 0; color: var(--primary-text-color); text-align: left; text-decoration: underline dotted; text-underline-offset: 3px; }
  .link.small { font-size: .85em; color: var(--secondary-text-color); margin-top: 8px; }
  .answer { margin-top: 10px; padding: 8px 10px; border-radius: 8px; background: var(--secondary-background-color, rgba(127,127,127,.08)); font-size: .9em; }
  .answer.bad { border-left: 3px solid var(--error-color, #c62828); }
  .answer.good { border-left: 3px solid var(--success-color, #2e7d32); }
  .answer ul { margin: 4px 0; padding-left: 18px; }
  .answer .row { margin-top: 8px; }
  .answer .chip { background: var(--card-background-color, transparent); }
  .empty { padding: 8px 0; color: var(--secondary-text-color); }
  .scrim { position: fixed; inset: 0; background: rgba(0,0,0,.45); z-index: 10; }
  .dialog { position: fixed; z-index: 11; left: 50%; top: 50%; transform: translate(-50%, -50%); width: min(480px, calc(100vw - 32px)); max-height: calc(100vh - 48px); overflow: auto; box-sizing: border-box;
    background: var(--card-background-color, #fff); color: var(--primary-text-color); border-radius: 16px; padding: 16px; box-shadow: 0 8px 32px rgba(0,0,0,.35); }
  .prio { list-style: none; margin: 8px 0 0; padding: 0; counter-reset: p; }
  .foot { display: flex; flex-direction: column; justify-content: flex-end; }
  .prio li.blk { display: flex; flex-direction: column; align-items: stretch; padding: 4px 8px; border: 1px solid var(--divider-color); border-radius: 8px; }
  .prio li.grp { border-color: var(--primary-color); background: rgba(127,127,127,.06); }
  .prio li.gap { display: flex; justify-content: center; padding: 3px 0; }
  .mem { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; padding: 4px 0; }
  .blk > .join { align-self: center; }
  .prio .pn { flex: 1 1 8em; }
  .ctl { display: flex; gap: 2px; margin-left: auto; }
  .icon { width: 32px; height: 32px; border: none; border-radius: 50%; background: transparent; color: var(--primary-text-color); display: inline-flex; align-items: center; justify-content: center; }
  .icon:hover:not([disabled]) { background: var(--secondary-background-color, rgba(127,127,127,.12)); }
  .join { height: 24px; padding: 0 10px; border-radius: 999px; border: 1px dashed var(--divider-color); background: transparent; color: var(--secondary-text-color); font-size: .8em; }
  .join.on { color: var(--primary-color); border: 1px solid var(--primary-color); }
  .bad { color: var(--error-color, #c62828); }
  .stat .v .muted, .draw .muted { font-size: .75em; }
</style>`;

customElements.define("solcharge-card", SolchargeCard);
window.customCards = window.customCards || [];
window.customCards.push({ type: "solcharge-card", name: "solcharge", description: "The site and every load, with each action close at hand." });
