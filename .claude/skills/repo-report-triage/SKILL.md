---
name: repo-report-triage
description: Triage one report (problem, request or question) filed on the public repository's issue forms. Judges the need for value and altitude, then proposes an outcome, routing, label and closing comment; authors into the graph only after the proposal is accepted. Use when asked to triage an issue or report.
---

# Triage a repository report

A report is evidence of a need, not an instruction. Judge it before anything is authored
(DEC-PUBLIC-REPO-TAKES-REPORTS-NOT-PULL-REQUESTS). Work on one report at a time. Follow the steps in order.

The steps in Part A only **decide the outcome**. What each outcome does is stated once, in the outcome table below.
Every report ends in exactly one row of that table; nothing is routed anywhere else.

## The outcome table

| Outcome | Applies when | Authors | Closing comment names | Label | Report |
|---|---|---|---|---|---|
| `accepted` | A defect in delivered behaviour (route: maintenance lane `DEL-MAINTENANCE`, tracing to the criterion it restores), or a missing or wrong criterion or new requirement (route: requirement) | Yes, after the maintainer accepts | What it became, with its node ID | `accepted` | Closed |
| `accepted in part` | Only part of the need passes step 7 | Yes, the part that passes, after the maintainer accepts | What the part became, with its node ID, and what was left out and why | `accepted in part` | Closed |
| `reframed` | The real need differs from the request as asked (step 8), and a requirement or defect fix meets it | Yes, like `accepted`, after the maintainer accepts | The need in one sentence, and what it became, with its node ID | `reframed` | Closed |
| owner | The need changes what the roadmap includes or excludes, or a persona's goals (step 7a) | No. A recommendation with reasons only | Nothing is posted until the owner decides | The label you recommend | Open until the owner decides |
| `declined` | Step 7 fails (not serving the direction, one site only, weakens a safety rule, not worth its cost) and no reframing meets a safe need | No | The reason, and what the reporter can do instead | `declined` | Closed |
| `already covered` | The graph, `docs/` or the README already does it or answers it | No | Where it is covered, or the answer itself, and the node ID when a requirement covers it | `already covered` | Closed |
| `needs information` | The report cannot be judged (step 2) | No | One specific question naming the missing thing | `needs information` | Open |

The kind labels `problem`, `request` and `question` come from the forms and stay on the report.

## Part A: decide and propose

Part A changes nothing.

1. **Read the report** (`gh issue view <n> --json title,body,labels,comments`). If it describes a security
   vulnerability, stop: do not triage in public. Point the reporter to the private route in `SECURITY.md` and tell
   the maintainer. Note the goal, what happened or got in the way, the impact, the area, the version and the device
   type.
2. **Check it can be judged.** A problem needs what is needed to reproduce it; a request or a question needs the
   goal. If it is missing and you cannot tell what is meant, the outcome is `needs information`: write the one
   specific question (never "please give more details"). Go to step 10.
3. **Strip the site.** Rewrite the goal in general terms. Addresses, hostnames, serial numbers, credentials and the
   reporter's name never go into the graph, a commit or a comment.
4. **Do the homework in the graph first.** From the area, run `./engine/staircase query "<the goal in plain words>"
   --mode hybrid --format json` from the worktree root, then `show` and `trace` the best matches, the governing
   decisions and the nearest requirements. Never answer from the code alone.
5. **Already covered?** If a requirement or decision already does what is asked, the outcome is `already covered`;
   say where. If the report is a defect in that covered behaviour, it is not covered: continue at step 7. Otherwise
   go to step 10.
6. **Question?** Answer it from the graph, `docs/` and the README in plain words. If the answer exists, the outcome is `already covered` and the answer is the closing comment; go to step 10. If the answer shows a missing or wrong
   requirement, treat it as a request and continue at step 7.
7. **Judge the need, in this order.**
   - **7a. Owner first.** Does the need change what the roadmap includes or excludes, or a persona's goals (for
     example a new class of load, a new kind of site)? If yes, the route is owner: write a recommendation with its
     reasons, author nothing, and go to step 10. This is checked before any decline below.
   - **7b.** Does the need serve a persona and the roadmap's direction (`./engine/staircase show` the personas and
     roadmap)? If it only fails to serve them (does not extend them), the outcome is `declined`.
   - **7c.** Does it hold for any site, rather than only this reporter's house, setup, tariff or device? If not, the
     outcome is `declined`, with a pointer to configuration when configuration can meet it
     (DEC-SITE-SPECIFICS-ARE-CONFIGURATION).
   - **7d.** Does meeting it keep every safety rule intact (no load raised on stale or missing data, no hard limit
     made adjustable over MQTT, no fail-safe removed)? If not, decline the request as asked; if a safe need sits
     behind it, continue with that need at step 8, otherwise the outcome is `declined`.
   - **7e.** Is it worth its cost against the guardrails (small graph, minimal dependencies)? If not, `declined`.
   Declined at any of 7b to 7e: go to step 10.
8. **Find the real need.** If the need behind the request differs from the request as asked (broader, narrower, or
   met another way, or a safe need found in 7d), the outcome is `reframed`; write the need in one sentence. Then
   continue at step 9 exactly as an accepted need does.
9. **Find the altitude** of a need that passed step 7 (or was reframed). A defect in delivered behaviour: route
   maintenance lane, outcome `accepted` (or `reframed`). A missing or wrong criterion or a new requirement: route
   requirement, outcome `accepted` (`accepted in part` when only part qualifies, or `reframed`). A need that changes
   the roadmap's scope or a persona's goals was already sent to the owner at 7a.
10. **Write the proposal and stop.** Show it to the maintainer, then **stop and wait for the maintainer's answer**.
    Do not author, comment, label or close until they answer. Shape:
    - Outcome and routing: the table row, and one of maintenance lane / requirement / owner / none
    - Label (from the table)
    - The need in one general sentence, free of site details
    - Graph nodes consulted
    - Closing comment (below)

### Closing comment

Plain language, three parts, no graph vocabulary beyond one reference: (1) thank the reporter and restate the need
in their terms; (2) the outcome and its reason, specific to their report; (3) what the table's "closing comment
names" column says for that row, with the node ID in brackets as a reference where it names one, for example "This
is now tracked as a fix to charging limits (REQ-EXAMPLE-001.C2)". Never mention labels, the graph engine or triage.

## Part B: act on the maintainer's answer

Run only after the maintainer accepts the proposal; follow the table row.

**B1. Author**, only for rows whose Authors column is Yes. Author the node with `/staircase-author`: a defect goes
into `DEL-MAINTENANCE` tracing to the criterion it restores; a new need goes to a requirement written to the
project's standard (need, not mechanism; any site). Commit the graph change on a branch and open a pull request
that cites the criteria; never push to `main`.

**B2. Comment, label, close.** Post the comment (`gh issue comment <n> --body-file -`) and set the label
(`gh issue edit <n> --add-label "<label>"`), then `gh issue close <n>` only where the table says Closed. For
`needs information` do not close. For the owner row post and close nothing until the owner decides, then follow the
row they choose.

## Outcome labels

The six outcome labels are those in the table. Create them once, and only after the owner confirms:
`gh label create "<name>" --description "<one line from the README>"` for each.

## Never

- Author anything from a report before the proposal exists and the maintainer has answered.
- Put a reporter's site details into the graph, a commit, a pull request or a comment.
- Cite a roadmap, epic, task or solution as a reason; cite requirements and decisions.
- Accept a request that weakens a safety rule as asked.
- Triage a security report in public (step 1 stops it).
