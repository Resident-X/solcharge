# solcharge — agent guide

A solar-aware scheduler for household loads. It shares spare solar between controllable loads (an EV charger
over OCPP, a heat pump hot water system, later others) by priority, while keeping grid import to a minimum. One
static Go daemon reads grid and PV power, decides what each load may draw, drives each load through a driver,
and exposes everything to Home Assistant over MQTT.

**State:** rebuild from a working single-load predecessor (v1). The requirement graph is being authored; no
code yet. What to do next comes from the graph (`staircase next`, `/staircase-queue`), not from this file.

## The graph is the authority

What the system must do, why, and what is left to build live in `specs/`, managed with staircase.
Read it through the engine (`./engine/staircase show|trace|query|gaps|tree|next`, add `--format json`),
and change it through the engine (`/staircase-author`), never by hand-editing `.req.yaml`.

- Requirements are written to ISO/IEC/IEEE 29148: each is a "shall" statement that is necessary, singular,
  unambiguous, verifiable and feasible, and the set is complete and consistent.
- Requirements state the need, never the mechanism. Test: does it still hold if the implementing technology is
  swapped? Mechanism goes in a decision node (where the choice would otherwise be reopened) or in the delivery
  chain. Thresholds and tuning constants are "the configured …"; values live in config and the tuning record.
- Requirements hold for any site. What a particular house has (which loads, their limits, priorities, targets,
  deadlines, tariff) is that site's configuration, not a requirement; the graph states engine behaviour that
  holds for every valid configuration. Devices are examples in rationale, never subjects of a requirement.
- Decompose only to the level that matters. Stop before a requirement is so specific that only one design could
  satisfy it; below that is design, not requirements.
- Nothing is locked in until it is merged to `main`. On an unmerged branch, fix or remove nodes outright (edit,
  delete, reset git state); deprecation and supersession are only for nodes `main` already holds.
- A decision node exists where a future session would otherwise reopen the question.
- A finding that matters later becomes a node. PR text and chat are not read again.
- Questions and issues start in the graph. When a question or problem comes up, do the homework in the graph first
  (`query`, `show`, `trace`, the governing decisions, definitions, journeys and sibling nodes) before asking the user
  or guessing from the code, so settled questions are not relitigated or rediscovered and no decision is deviated
  from by accident. The graph is not always right: a finding may contradict a decision and invalidate it. Then say
  so, with the node, and amend or supersede it deliberately. If the graph does not hold the answer, that gap is a
  finding: settle it and record it as a node, so the next session finds it there.
- Homework for questions starts with the user. When you have a question, look in the graph for the journeys, personas,
  related requirements, and parent and linked nodes, and what their intent was. Think about what a user actually needs
  from the software, how they would need and expect it to work, and how it can be useful and obvious for them.
- GitHub reports are triaged with `/repo-report-triage`: judged for value and altitude, authored into graph nodes only
  when accepted, then closed with an outcome label and a pointer to the node.

## Delivery chain

The levels are roadmap (`RM-`), epic (`DEL-`) and task (`TSK-`); solutions (`SOL-`) are the buildable leaves, one
PR each. A level exists only where the work beneath it warrants one:

- A roadmap's criteria are its phases. A phase holds epics, or tasks directly when its work is a small set of
  solutions.
- An epic groups several tasks. Do not create an epic over a single task.
- Solutions attach to a task. A solution may attach directly to an existing epic when a task would only wrap that
  one solution; never author a task just to hold a single solution.
- Slice solutions large. A solution is the largest coherent change one build can implement and evidence in one
  PR: often a whole small task, otherwise a few per task. Split only where a part needs a decision settled first,
  or where parts can be proven independently and would otherwise make the PR too big to review. Every criterion
  still needs its evidence, so size never lowers the bar.
- A roadmap, an epic, or a task that stands as a phase by itself carries, when it delivers something a user would
  notice, an end-to-end criterion closed by evidence (`direct_evidence`), not only by its children finishing. The
  proof is a one-off demonstration unless it guards regressions cheaply (for example in virtual time), in which
  case it is an ongoing test.
- **Fixes and upkeep go in `DEL-MAINTENANCE`**, a continuous lane outside the roadmap's phases
  (`attributes.closure: continuous`, `attributes.role: maintenance`): never sealed, its state only the roll-up of
  what it holds, one cascade criterion (`DEL-MAINTENANCE.C1`; never add one per item). Defects in delivered
  behaviour, cleanup, dependency and toolchain updates, a red daily run, and remediation of work that shipped short
  attach as a child task or solution that traces to the requirement criterion it restores; a child that cannot name
  that criterion is unscoped, not maintenance. A defect in the criterion being built is fixed in place, not filed;
  a criterion that said the wrong thing is superseded instead (DEC-MAINTENANCE-CONTINUOUS-LANE).
  **Filing bar:** a finding becomes a node only if it affects a user journey or is needed to meet a requirement
  criterion (safety included); anything else is fixed in place when small, or dropped. An unfixed shortfall stays as an
  open (unattested) requirement criterion: no separate gap record, and it is not filed again. Reviews block only on the criteria being built.
- There is no milestone level. Upstream skills and docs that say "milestone" mean whichever of epic or task fits
  here.

## Keep it small

Part of the point of this repo is to show that staircase fits a small project. Guardrails:

- Graph size for the first release: about 300–500 nodes. Growing past that is a finding to report against
  staircase, not a licence to keep going.
- Every slice is one PR that ships code or proof. Graph-only PRs are the exception.
- No restating the graph in prose docs. Docs here are for humans: README, setup, the MQTT contract.

## Rules

- **Safety.** A load's current or power is never raised on stale or missing data; every uncertain path falls to
  the load's floor or off. Hard limits come from the config file and cannot be raised over MQTT.
- **Pure core.** Decision logic has no I/O and no `time.Now()`; clock and inputs are injected, so every control
  behaviour has a deterministic test.
- **Minimal dependencies.** Go standard library first. No frameworks; no build step for the HA card.
- Static binary, `CGO_ENABLED=0`, linux/amd64 target; must also build and test on darwin/arm64.
- Every claim of "works" needs a command that proves it (a test, a simulator run, a curl).
- **Fast builds.** A build runs the whole fast suite through the toolchain's test cache, so only the tests a change
  affects re-run; slow tests never run in a build. A test
  that cannot fit the configured target (recorded days, benchmark, live simulation, or an end-to-end day that
  outgrows it) is marked slow, runs on demand for its area, and runs in full once a day against `main`
  (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
- **Requirements are attested on proof from outside the behaviour.** A requirement, obligation or journey criterion
  attests only on proof through the outside of the behaviour it states, never through one implementation's
  internals: control through the decision boundary (readings and requests in, commands and reasons out, in virtual
  time), configuration through the configuration given and what is reported or refused, commissioning through a run
  against a simulated device, persistence through records that survive a restart, a whole program by running it,
  a journey by walking it. Every clause with a condition or threshold has a positive, a near-miss and a boundary
  case. A standing obligation that constrains every future change attests on the mechanical gate that enforces it.
  A clause resting only on solution tests is left unattested and named
  (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).
- **Public-clean.** No secrets, no site addresses, hostnames or device identifiers, and no recorded site data
  in this repo. Recorded days are read from `$SOLCHARGE_REAL_DAYS` when set; tests that need them skip
  otherwise. Synthetic scenarios are the main test data. Before committing, an agent confirms nothing real
  (hostnames, addresses, device identifiers, recorded data) appears in code, fixtures, docs, commit messages or
  PR text; the owner's private list (`$SOLCHARGE_PRIVATE_NAMES`) is the authority on what counts as real.
- Changes to a deployed host need the owner's confirmation first.
- **Code cites living nodes.** A comment cites the requirement, obligation or journey criterion, decision or
  definition a rule implements or a test verifies, never a roadmap, epic, task or solution: those freeze once
  delivered and go stale when later work changes the rule. Work items belong in commit messages, PRs and
  evidence (DEC-CODE-CITES-LIVING-NODES).
- **Report in plain summaries.** Tell users the key points as a clear, simple summary of intent: what the system
  will do and why. Leave out node lists, criteria and inventories unless asked; users ask for more detail when
  they want it.
- **Long-running subagents.** When a subagent (a headless `claude -p` dispatch or a background agent) will run
  longer than a few minutes, schedule a check-in every 30 minutes for as long as it runs. Each check-in keeps the
  session's prompt cache warm and gives the user a short status read from the end of the subagent's transcript
  (`~/.claude/projects/<working-dir>/<session>.jsonl`): what it is doing, what it has committed, and whether it has
  written nothing for 20 minutes. The check-in moves on to the next step and removes itself when the subagent
  finishes.

## Workflow

```sh
task sc:init          # fresh clone: staircase binary, skills, embedder, index, git hooks
task sc:index         # after a pull
task sc:update        # newer staircase binary and skills
```

Work reaches `main` only through pull requests (the pre-push hook refuses a direct push). Branch as
`req/<NODE-ID>/<slug>`; commit messages cite the criteria they advance: `feat(alloc): … [REQ-X.C1, .C2]`.
`/staircase-build` runs a slice end to end, including the blind review.
PRs land as merge commits only (squash and rebase are off): evidence cites branch commit SHAs, which must stay
in `main`'s history. `git log --first-parent --oneline` reads the history one line per PR.

Machine-specific context (where the predecessor repos and the site live) is in `CLAUDE.local.md`, which is
git-ignored.
