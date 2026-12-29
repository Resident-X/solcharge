---
name: start-work
description: Operator skill owned by this repository (the upstream start-work targets the Staircase engine's own epics, so `task sc:sync-skills` skips it via SKIP_SKILLS and this copy is tracked) — the entry point for a build or slicing session on the solcharge graph. Reads the latest daily full verification of main when it exists, then asks the operator to pick a target from the open roadmaps, epics and phase tasks it reads from the graph before doing anything else, then sets up a fresh worktree off the latest main, asks `next` what is actionable, lets the operator pick, and routes the pick to /stage0-build (solutions) or /staircase-plan (tasks to slice). Holds the operator's session policy: when to continue, when to pause, how to fan out. Use at the start of every delivery session.
---

# Start work — pick an item from `next` and route it

A **thin launcher** for this repository. Process rules live in the skills it routes to (`/stage0-build`,
`/staircase-build`, `/staircase-plan`) and in AGENTS.md (delivery levels, slice size, fast builds, safety). This
file holds only the session steps and the operator's pause policy, never a copy of their rules.

## Steps (in order)

1. **Sync, daily result, then target.** First bring the main checkout up to date, so every read below sees what
   has merged. If it is on `main` and clean (`git status --porcelain` is empty), run `git pull --ff-only origin
   main`; otherwise run `git fetch origin main` only and say the counts below may be stale. If the pull changed
   `.claude/skills/start-work/SKILL.md`, read this file again before continuing, so a merged change to this skill
   takes effect in this session. Then `task sc:index` and `./engine/staircase --format json attestation sweep`
   (it only adds missing entries to the local queue, so it is safe to repeat; it attests nothing, and every path that
   attests a requirement-chain criterion judges it against DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).

   Then one read of the latest daily full verification of
   `main`: run `task check:daily` if the Taskfile has it (`task --list-all | grep -q '^\* check:daily'`). Its first
   output line is the verdict word: `green`, `red`, `none` or `unknown`. Until that task exists, the result is
   `none (daily run not set up yet)`. Show the result above the list and do not investigate it. A `red` result adds
   an option 0, *fix the daily failure*, with its run link; on that pick, investigate the run and target a
   corrective solution under the maintenance lane. `unknown` or `none` adds no option and
   does not delay the target question.

   Next to the daily result, show one line on closure, from `python3 .claude/skills/start-work/closure-count.py`
   in the main checkout (when the script is missing, say so and give no counts). It prints three counts, each with
   the criteria behind it:
   - **Changed since last attested:** what is linked to the criterion differs from its newest attestation.
   - **Open, never attested:** a requirement criterion the graph lists as a gap, with no attestation record.
   - **Open, withdrawn or failed:** a requirement criterion the graph lists as a gap, whose record no longer holds.

   Do not report the queue's own re-attestation flags: the engine keeps flagging an older record after a newer
   one covers the same criterion, and nothing dismisses the flag.

   Builds attest what they complete from the graph (stage0-build Step 5c). This sweep is only the backstop: it
   catches backlog an earlier build missed and criteria that need re-attestation. Anything it finds shows up here at
   the start of the next session; it is not an option in the list unless the operator picks Other.

   Then ask the target question at once. Build its list from one read of the whole delivery chain,
   `./engine/staircase tree --open --depth 2 --format json` from the main checkout, and run nothing else before
   the operator answers. Name no node from memory: the list is whatever the read returns, so new roadmaps and
   epics appear and finished ones drop out on their own. The read is current after the pull; when the pull was
   skipped it may lag `main`, which is fine for a menu, and step 4's `next` runs against the fresh worktree. List, in this order:
   1. Each open roadmap the read returns, as *whole roadmap* (`next` picks the highest-leverage item across it).
   2. Under each roadmap, its open epics and phase tasks in the build order the read gives. Show each as
      `id — title` with its category (epic or task), and an epic's open tasks indented under it.
   3. **Maintenance**: each root the read returns that is not a roadmap (the continuous maintenance lane sits
      outside the phases, so it appears as its own root). Show it with only the open children that can be actioned now (state `ready-build` or
      `awaiting-confirmation`); leave out `blocked` children, and say how many were left out. On this pick,
      the operator says what needs fixing; find or author the child that owns it per AGENTS.md before building.
   4. **Other.** The operator names a node.

   If the tree read fails (no binary, no index), show only Other and say why the list is missing. Do not go and
   fix it before asking.
2. **Worktree (only after the pick).** `git fetch origin main` now, so the worktree includes everything merged
   since the session started; then `git worktree add -b <tmp-branch> ../solcharge-wt-<random> origin/main`. The
   Bash tool's working directory falls back to the main checkout between calls, so prefix every command with
   `cd <worktree> &&`. Copy `CLAUDE.local.md` from the main checkout into the worktree (it is untracked and holds
   where the predecessor repos and recorded days live).
3. **Rebuild.** `task sc:init` in the worktree: engine, upstream skills, embedder link, index, git hooks. The
   homework's hybrid search needs the embedder.
4. **Find work.** `./engine/staircase next <TARGET-ID> --format json`. Read the whole payload: it is
   self-describing, so take each value with the meaning shipped beside it.
5. **Choose.** Show the top 5 actionable items with their kind and ask the operator to pick:
   - `ready-build`: build a solution.
   - `awaiting-confirmation`: a solution whose brief must be confirmed before it can be built.
   - `slice-needed`: slice a task (or an epic's own end-to-end criterion).

   The operator may name an item outside the five. Items in different `next --lanes` lanes can run in parallel
   sessions; blocked items wait for their `depends-on`.
6. **Branch.** `git -C <worktree> branch -m req/<CHOSEN-ID>/<short-slug>`.
7. **Run. Do not skip; start it immediately:**
   - `ready-build` or `awaiting-confirmation` → `/stage0-build <SOL-ID>`. For `awaiting-confirmation`, its Step 1b
     confirms the brief before the build.
   - `slice-needed` → `/stage0-build` Step 0, then `/staircase-plan` on the item, slicing large per AGENTS.md
     ("Slice solutions large"). **The session ends at the graph PR** (author → validate → blind review → PR).
     Building the new solutions is a new session started from `/start-work`. Never cross from slicing into code in
     one session.
8. **Close.** When the PR is raised, give the end-of-session summary in plain terms (what now works and how it was
   proven). Name every engine or skill usage problem met during the session (a command that misbehaved, a skill
   step that did not fit this repository) so the operator can decide whether to report it upstream.

## Session policy

- **Goal: deliver each leaf quickly and correctly.** Compute and wall-clock time are the scarce resources; spend
  them only where they buy confidence about the delta.
- **Continue automatically** when the path is clear, either obvious from the start or made clear by homework, and
  you are not recommending a model change. A model change is the operator's call (`/staircase-build`'s
  tier-inadequacy rule).
- **Facts and user-visible choices are the operator's.** A fact only the operator holds (their site, their
  devices, what a device actually does on the bench) and a choice a user would notice (a margin, a device
  behaviour, a trade-off against the predecessor) are brought to them with a recommendation, never settled on
  their behalf. Phrase it as a concrete user scenario with each option's pros and cons for the user, and record
  the answer at the user level (journey, requirement or decision) before deriving the implementation. Internal
  design and implementation detail are yours to settle. Homework supplies the facts the choice rests on.
- **The deployed site is the owner's.** Changing a deployed host, or anything that touches the real site's devices
  or measurement feed, needs the operator's confirmation first, every time (AGENTS.md).
- **Homework before any pause.** When something is unclear, blocked or contradictory with no obvious
  best-practice answer, fan out in parallel (foreground) to:
  - recent commits and PRs;
  - the personas and journeys the work serves;
  - related requirements and decisions, including cross-cutting ones found by `query`, not only the item's
    lineage;
  - the predecessor's design, tuning and research docs and its engine tests (paths in `CLAUDE.local.md`), which
    are the parity oracle and the record of rejected variants.

  Pick each agent's model tier by its task, resolve it through `/staircase-wf`'s tier→model table, and tell the
  operator the tier chosen. Tell every
  agent to discover with the engine CLI (`capabilities <cmd>` on an unknown flag), never guess commands, and report
  node IDs and conclusions, not file dumps. Tell each agent that time matters: do not spend time that can be
  avoided. Fan out again on specifics if the first pass raises new unknowns.
- **Then decide.** Look for the common cause behind a failure or finding, not its local symptom. If the homework
  makes the correct choice clear (strategic, maintainable, reusing a shared seam where reasonable; correct, not
  easy), proceed, even if it differs from these steps. Pause only if it is still
  genuinely unclear, and bring a plain-language recommendation grounded in the graph and the work done, never a
  blind "which do you want?".
- **Re-enter narrow.** Re-enter at the narrowest workflow state and subagent that fixes the problem; a local fix
  never restarts a whole build or review cycle.
- **A failure that is not the slice's.** When a check fails on something the branch did not touch, first
  `git fetch` and look at what has merged to `main` since the worktree was cut. Another session may already have
  fixed it, and a rebase clears it. Only if `main` still carries it, find or author the maintenance-lane solution
  that owns it, and have the blocked solution `depends-on` it.
- **Fast checks only.** A build runs the whole fast suite through the test cache, so only affected tests re-run; slow tests run
  on demand for the area being changed (AGENTS.md, DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
- **Hard stops** (`/stage0-build`): a finding class that recurs in a later review round, and the end of fix
  round 3 without a clean review. These signal a design problem: step back, work out the general pattern, record
  it in the governing decision and continue (`/stage0-build` Step 5). They are not a reason to ask the operator
  about internal design.
- **Token discipline.** Keep the main context light: delegate reading to fresh, narrowly-briefed agents and keep
  only their conclusions.
