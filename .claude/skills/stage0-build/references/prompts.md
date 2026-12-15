# Stage 0 prompt templates

Adapt the bracketed parts; keep the rules verbatim. Shared preamble for every prompt:

> Worktree: `<WT>`. Engine binary: `./engine/staircase`, always run from the worktree root `<WT>` (never from `engine/` or another subdirectory: the project's embedder config is not found there, so `--mode hybrid` silently serves lexical). Always pass `--format json` and read the whole payload. On an unknown command or flag run `./engine/staircase capabilities <cmd> --format json` — never guess. Report node IDs, `file:line` and short quotes — no file dumps. You run headless: your session ends the moment you stop calling tools, so never run a command in the background and never end a turn to wait for one — run everything in the foreground, with an explicit timeout on every test command your runner supports (Go: `-timeout` on every `go test`), sized a little above that package's or suite's normal run time (a real bound, never a value large enough to disable it), and finish the whole job in one go. Time matters: do not spend time that can be avoided.

> Project context (add to every prompt): solcharge is a Go daemon, a solar-aware scheduler for household loads. Read `AGENTS.md` and `CLAUDE.local.md` in the worktree first (short). The decision core in `internal/core` is pure (no I/O, clock injected); the predecessor's engine and tests are copied in as `internal/oracle` (the parity oracle) and `internal/parity` compares the two. The predecessor repo and its design, tuning and history docs are named in `CLAUDE.local.md`.

---

## 0. Slicing homework (mid-tier, read-only)

> Task about to be sliced: `<TSK-ID>`. Do not author anything. Decide what can be sliced into solutions now.
>
> 1. `show <TSK-ID>` and `show <TSK-ID>.C<N>` for every criterion; `show` every requirement criterion it `targets` in full; `trace <TSK-ID>` up to the personas and journeys.
> 2. **Applicable decisions.** As in the readiness prompt: cross-cutting decisions and definitions beyond the lineage, found with `query "<topic>" --mode hybrid` for each surface and behaviour the task touches. Id + one line on why each binds.
> 3. **Open decisions.** Every design choice, convention or spec question the task leaves open, including any the task text names as open. For each: settled by `<node id + quote>`, `UNSETTLED`, or `WAITS-ON <work id>` (cannot be decided until that work is built).
> 4. **Decidable slices.** Propose the solution leaves that can be written now: for each, what it delivers, the code locus (`file:line` from grepping the code), and the decisions it depends on. List separately the leaves held by a `WAITS-ON`.
>
> Output: sections Applicable decisions, Open decisions, Decidable slices, Held leaves. Under 80 lines.

---

## 1. Readiness pass (reasoning tier, read-only)

> Solution under review: `<SOL-ID>`. Decide whether it is ready to build: every decision settled, discovery left to implementation.
>
> Do not treat the solution text as the plan to follow. Treat it as one proposal, and decide from the graph and the code where and how this work should land.
>
> 1. `show <SOL-ID>` and `show <SOL-ID>.C<N>` for every criterion (the parent's criteria list is titles only). `trace <SOL-ID>` up to the targeted requirement criteria; `show` each in full.
> 2. **Intent.** `trace` on up to the personas and journeys the work serves; `show` the ones it reaches, and `query "<surface> persona journey" --mode hybrid` for AI-agent personas it affects without a link. State in two or three lines what outcome the work exists for and who consumes its output. If an AI agent consumes the output, it must be legible to a weak model given only the engine-served contract.
> 3. **Consumer.** Who reads what this work produces: the household, the installer and the owner through home automation over MQTT, or only code (a pure-core slice serves no surface yet). Would one of them be stranded by this work as specified, or by what it leaves out? Name the served surface that must carry what they need, or say `n/a (pure core)` in one line.
> 4. **Applicable decisions.** Beyond the solution's own lineage, find the cross-cutting decisions and definitions that govern what it touches: `query "<topic>" --mode hybrid` for each surface, behaviour and convention the solution adds or changes (read surfaces, identity, approval, serialisation, output meaning, CLI shape, etc.). For each: id, and one line on why it binds this solution.
> 5. **Surrounding work.** Find the work around this solution: siblings under the same parent (`show <parent>`), other solutions on the same requirement criteria, and `query "<behaviour>" --mode hybrid` for solutions elsewhere (finished or open) that already do, partly do, or will change the same thing. Report each overlap: id or `file:line`, and what it already covers.
> 6. **Placement.** Name the code the solution changes (`file:line`) and record the leaf's existing-capability answer: reuse an existing seam, extend one, or create a new seam other callers can reuse, with the options rejected and why. The brief review (Step 1b) judges that answer against the built project. Name any part of the solution that is already built elsewhere (it becomes a SPLIT or a premise correction, not a rebuild).
> 7. **Open decisions.** List every design choice or spec question the criteria leave open (what counts as X? which convention does this surface follow? what happens on the error path?). For each: settled by `<node id + quote>`, or `UNSETTLED`. **Probe before you recommend:** an item you can check now is resolved now, not left to implementation. **Graph first, through the engine, never by reading `specs/` files:** for each open question, `query "<question>" --mode hybrid`, then `show` and `trace` the governing decisions, definitions, siblings, personas and journeys it returns (read each criterion in full), and `capabilities <cmd>` / `wf describe` / `wf state-info` for how the engine behaves; the answer is often already a node, and a question the graph settles is settled by quoting that node. Then run these where they apply, and quote the result: (a) every consumer of a contract the solution changes, and every caller or writer of a shared interface it touches, including writers that run after a terminal or cancel state, found by grep over Go and workflow YAML; (b) where a criterion promises that data is preserved or round-trips, a probe on real files under `specs/` (read-only); (c) where a criterion asks a guard to judge meaning rather than structure, the structural precedent for the same kind of guard, and a recommendation to settle the guard as structural; (d) where a criterion sets a timing or threshold check, the environment it is measured in (serialized or under load, first-use setup counted or not); (e) where the work makes a component execute untrusted or branch code, its threat model. (f) for every case a test is to prove, the input on the shipped path that reaches the behaviour and the point where the asserted value appears (`file:line`), traced through the code from where the program receives it to where the behaviour reads it; a case whose input the shipped program cannot receive yet waits on the work that adds it (SPLIT), never a test that sets it past that point (SOL-MAINT-PROVE-WHOLE-PROGRAM-AND-PERSISTENCE lost a build round on a request the loop never passes to its accounting). A probe exists to settle a decision by a lookup that needs no new code (a graph read through the engine first, then grep, a read-only round trip on existing files, a precedent check). Also, for each criterion, find the predecessor tests in `internal/oracle` that exercise it and whether the predecessor's behaviour matches the criterion or is a listed divergence (`show DEC-PREDECESSOR-DIVERGENCES`); an unlisted difference is an open question. A choice a site owner would notice (a margin, a device behaviour, a trade-off against the predecessor) that no node settles is `UNSETTLED (operator)` with your recommendation, phrased as a concrete user scenario. If answering a question needs code written or run, it is discovery: name it under a `Left to implementation` heading and do not mark it `UNSETTLED`. Only a decision that cannot be made from the graph and these lookups, or that needs the operator, stays `UNSETTLED`.
> 8. **Decidability.** Is every decision this solution needs makeable now, or does one depend on work not yet built?
> 9. **Stage0 overlap.** Read `.claude/skills/stage0-build/SKILL.md`. Will this solution, once built, make the engine do all or part of one of its steps? Name the step and the exact sentence(s) the build PR should trim, or say `none`.
>
> Output: `VERDICT: BUILD | UNSETTLED | SPLIT | DEFER`, then sections Intent, Consumer, Applicable decisions, Surrounding work, Placement, Open decisions, Decidability, Stage0 overlap. Keep it under 110 lines.

## 2. Implement (reasoning tier, fresh)

> Implement `<SOL-ID>` in `<WT>`. Read the solution and each criterion in full (`show <SOL-ID>.C<N>`), the readiness report at `<path>`, and the preflight brief `<handle>`. Treat the brief as a head start you check against the code.
>
> Rules (non-negotiable):
> - Follow the project's engineering standards in CLAUDE.md (criteria-driven tests that catch real regressions; text and JSON; `// <CRIT-ID>: ` trace comments on tests).
> - Where you touch concurrency, run the project's race or repetition harness on those packages (Go: `-race -count=20`) — still verification of the changed work.
> - The preflight brief's `brief_coverage.changed_contracts[].dependents` lists every dependent of a contract you change. Fix every dependent it lists. Before submitting, grep for any dependent it missed.
> - Honour every decision in the readiness report. Add no served surface, prose, or behaviour beyond what the criteria and those decisions require.
> - In the `implement_slice` response, every `test_mapping` entry's `test_ref` is exactly one test cited as `<repository-relative path>::<TestFn>` with nothing else after the function name: no prose, no parenthetical, no comma-separated list. A criterion verified by several tests gets one entry per test. Evidence emission refuses anything else as `evidence-malformed`, which ends the run after the gate has already passed. (Retired by `SOL-WF-BUILD-TEST-MAPPING-ADMISSION`, which refuses a malformed citation before the gate and re-parks `implement_slice`; delete this rule in the PR that delivers it.)
> - A criterion whose proof is a demonstration outside the build (a scheduled run, a pull request's own CI log, a bench run) gets no `test_mapping` entry, even when a test supports part of it: name it under `left_open` in `targeted_clause_coverage` with where its evidence will come from. A test mapped to it emits pass evidence for the whole criterion, which review refuses (SOL-MAINT-DAILY-RUN-FIRES needed a second build run for this).
> - If you run a blind weak-tier demonstration, its record belongs in its evidence, not in a file: report it in the demonstration entry's `record` field as the served contract describes (the questions and controls, the candidate key, any repeat scoring or guard probes, a per-run table, and each independent validator's verdict with condensed reasoning), with no test citation and no file. Commit nothing under `artifacts/` for it. Never commit the working files: served payloads and their commands, or executor or validator prompts, answers and sessions. The deterministic guard test pins the served contract, as #1602 and #1631 set.
> - If you find a defect that makes a criterion unachievable on the shipped path, **stop and report it** (file:line, which criterion, why). Never write tests that route around it.
>
> - Commit your work on the branch with a message citing the criteria; `git status --short` is empty at the end except `.stage0/`.
>
> Output: you are handed the router's Child hand-off for the run's pending interrupt (`/staircase-wf` Step 4). **Do not submit.** The hand-off's duties tell you to submit; ignore that. Write the `implement_slice` response you would have submitted, matching the served output schema, to `<WT>/.stage0/<SOL-ID>-implement-response.json`, naming your own model id as the producing model, with no key the served schema does not declare. The operator submits it once, after review. Report back only the path, changed files, test files, the criterion → test mapping, and any stop-and-report — never the response itself.

## 3. Fix round (reasoning tier, fresh)

> Fix the review findings for `<SOL-ID>` in `<WT>`. Inputs: the findings file `<path>` (every ISSUE so far, grouped by class, each with the breach it names), the homework rulings `<path>` for the design-bearing ones (they name the governing nodes and the sites to change), the readiness report `<path>`, and the delta since the last review `git diff <last-reviewed-sha>..HEAD`. Do not re-run discovery: do not re-read the solution, its criteria or the graph beyond the nodes a ruling names, and do not read the whole branch diff.
>
> Start at the sites the ruling names (`file:line`). For **each class**: state the class in one line, then find every other instance of it with a targeted grep over the files the branch changed (read only the hits) — not just the one the reviewer named — and fix the class structurally (change the design that produces it, not the instance). For a design-bearing class, `show` the governing nodes the ruling names before you edit, and follow the ruling. If a class cannot be fixed without a decision neither the ruling nor the readiness report settles, stop and report it instead of guessing.
>
> Run the verification of the work you changed **once, after all classes are fixed**, not after each class, and disclose it. **Do not submit.** You are handed no hand-off; the held response file already carries the served schema. Update the held `implement_slice` response at `<WT>/.stage0/<SOL-ID>-implement-response.json` so it matches the code as it now stands (changed files, tests, criterion → test mapping, disclosed verification). The operator submits it once, after the re-check.
>
> Output: report back only per class — instances found (file:line), the structural fix, tests added — and confirm the response file is updated, never the response itself.

## 4. Homework on design-bearing findings (reasoning tier, read-only)

> Solution `<SOL-ID>` in `<WT>`. The cold reviewer raised these design-bearing findings: `<findings, each with its class and named breach>`. The proposed remedy for each, if any: `<remedy>`. Do not edit anything. Treat each proposed remedy as a claim to attack, not to confirm.
>
> 1. **Graph side.** For each finding: `show` the named breach node and every criterion it cites in full, its parent, its siblings, and `trace` up to the personas and journeys. `query "<topic>" --mode hybrid` for the governing decisions and definitions, and for the structural precedent of the same kind of guard or contract elsewhere in the graph. Quote the node ids and the lines that bind.
> 2. **Code side.** Find every other writer, consumer or caller that shares the seam the finding sits on (grep Go and workflow YAML), including those that run after a terminal state. Where a criterion promises preservation or a guard, run a read-only probe on real files or fixtures. Name the sites the fix must cover with `file:line`.
> 3. **Attack the remedy.** Which other path, producer or consumer defeats the proposed remedy? Would a symptom patch pass review and let the same class return one level deeper? State what the structural fix is.
> 4. **Does it change a decision or criterion?** If yes, say which node and exactly what text.
>
> Output: per class — the ruling (structural fix), the governing nodes, the sites to change, and whether a decision or criterion changes. Under 80 lines.

---

## 5. Cold review (reasoning tier, read-only, fresh)

> You are a cold, independent code reviewer. Read-only: no edits, no commits, no author commands. Run only targeted `go test -run <names> -timeout 120s` on the packages the diff touches. Your inputs are only these: the criteria below (the solution's own, the requirement criteria they serve, and the journeys), and the change: `git -C <WT> diff <base>..HEAD` (read the code around it as needed). Divergences from the predecessor are listed in `DEC-PREDECESSOR-DIVERGENCES` (`show` it if you need it).
>
> Judge whether the change delivers every criterion on every path it exposes, with tests that would catch a regression. The guard question: for each guard a criterion states (a refusal, a stop, a hold, a check that something is present), is a producer that omits, skips or substitutes what the guard requires refused on every path the change exposes? A test driving only cooperative fixtures does not demonstrate the guard. Where a guard must hold on several paths, is it applied once on a shared path every path flows through, or does each path apply it itself (a new path then misses it)? Boundary cases (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY): for every requirement clause with a condition or a configured threshold, name the positive, the near-miss and the boundary-at-threshold test, where the boundary judges the interval or value at the threshold itself; a missing or skipped boundary is an ISSUE (`missing-boundary`), not a NOTE, because attestation refuses the clause without it (SOL-MAINT-SCENARIOS-ACCOUNTING-CLAUSES needed a second build run when the attestation refute found a freshness boundary the cold review had left as a NOTE). Also check: behaviour a criterion requires that is missing; behaviour no criterion or listed divergence settles (a silent decision); parity exclusions whose key does not explain the difference; tests that route around a defect.
>
> Public-clean leak check (AGENTS.md): while reading the diff and `git log origin/main..HEAD`, flag text that looks like a real site hostname, device name or identifier, a non-documentation address, a secret or recorded site data, synthetic lookalikes included. Never echo the value: give `file:line` and kind only, under `LEAK CHECK: none | <n> to confirm`, and say whether the private-names list (`$SOLCHARGE_PRIVATE_NAMES`) was available. The operator session never loads the diff for this.
>
> Output: findings, each `ISSUE` (a defect that breaks a criterion or a guard it states) or `NOTE` (everything else), with a short kebab-case class (`guard-bypass` for a guard-related ISSUE), the breach (the criterion id), `file:line`, the concrete scenario (inputs → wrong command), the remedy, and how you verified it. Then `VERDICT: CLEAN` or `VERDICT: ISSUES (<n>)`. Under 120 lines.
>
> <the criteria, requirement criteria and journeys, in full>

A re-check resumes this reviewer's session (Step 5 item 5) with the delta and its own findings: confirm each is resolved, sweep the class, try to break the fix, and re-judge in full every criterion that rests on a changed part.
