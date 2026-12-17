---
name: repo-report-triage
description: Triage one report (problem, request or question) filed on the public repository's issue forms. Judges the need for value and altitude, then proposes an outcome, routing, label and closing comment; authors into the graph only after the proposal is accepted. Use when asked to triage an issue or report.
---

# Triage a repository report

A report is evidence of a need, not an instruction. Judge it before anything is authored
(DEC-PUBLIC-REPO-TAKES-REPORTS-NOT-PULL-REQUESTS). Work on one report at a time. Follow the steps in order.

The work has two parts. **Part A judges and proposes** and changes nothing. **Part B authors and closes** and runs
only on a proposal the maintainer accepts, or on one Part A marks as settled by triage itself.

## Part A: judge and propose

1. **Read the report** (`gh issue view <n> --json title,body,labels,comments`). Its kind label is `problem`,
   `request` or `question`. Note the goal, what happened or got in the way, the impact, the area, the version and
   the device type.
2. **Check it can be judged.** A problem needs what is needed to reproduce it; a request needs the goal. If the goal
   or the reproduction is missing and you cannot tell what is meant, the outcome is **needs information**: write
   one specific question that names the missing thing (never "please give more details"), propose label
   `needs information`, leave the report open, and stop.
3. **Strip the site.** Rewrite the goal in general terms. Addresses, hostnames, serial numbers, credentials and the
   reporter's name never go into the graph, a commit or a comment.
4. **Do the homework in the graph first.** From the area, run `./engine/staircase query "<the goal in plain words>"
   --mode hybrid --format json` from the worktree root, then `show` and `trace` the best matches, the governing
   decisions and the nearest requirements. Never answer from the code alone.
5. **If the graph already covers it**, the outcome is **already covered**. Say where (the requirement or decision
   and what it does). If the report is a defect in that covered behaviour, go to step 7 instead.
6. **Question?** Answer it from the graph, `docs/` and the README in plain words. Outcome **already covered**
   when the answer is "it does this already, here is how", otherwise **accepted** only if the question exposes a
   missing or wrong requirement (then continue as a request). Propose the answer as the closing comment. Stop.
7. **Judge the value** with these three questions. Any "no" is **declined** with the reason, except where noted:
   - Does the need serve a persona and the roadmap's direction (`./engine/staircase show` the personas and roadmap)?
   - Does it hold for any site, or only for this reporter's house, setup, tariff or device? One-site needs are
     **declined**, with a pointer to configuration (DEC-SITE-SPECIFICS-ARE-CONFIGURATION) when configuration can
     meet it.
   - Would meeting it weaken a safety rule (a load raised on stale or missing data, a hard limit made adjustable
     over MQTT, a fail-safe removed)? Then **decline** the request as asked. If a safe need sits behind it, say so
     and use **reframed** for that need instead.
   - Is it worth its cost against the guardrails (small graph, minimal dependencies)? If not, **declined**.
8. **Find the real need.** If the need behind the request differs from the request as asked (broader, narrower, or
   met another way), the outcome is **reframed**: write the need in one sentence and say so in the comment.
9. **Find the altitude.** The highest level the need reaches:
   - a defect in delivered behaviour → route: **maintenance lane** (`DEL-MAINTENANCE`), a task or solution that
     traces to the requirement criterion it restores; outcome **accepted**;
   - a missing or wrong criterion, or a new requirement → route: **requirement**, delivery only when scheduled;
     outcome **accepted** (or **accepted in part** when only part qualifies);
   - a change to what the roadmap includes or excludes, or to a persona's goals → route: **owner**. Write a
     recommendation with its reasons and **author nothing**. The label is the one you recommend, the closing
     comment waits for the owner's call.
10. **Write the proposal** and show it to the maintainer, using exactly this shape:
    - Outcome (one of: accepted, accepted in part, reframed, declined, already covered, needs information)
    - Label (the outcome as the label name)
    - Routing (maintenance lane / requirement / owner / none)
    - The need in one general sentence, free of site details
    - Graph nodes consulted
    - Closing comment (below)

### Closing comment

Plain language, three parts, no graph vocabulary beyond one reference: (1) thank the reporter and restate the need
in their terms; (2) the outcome and its reason, specific to their report; (3) for accepted outcomes, what it became
in plain words with the node ID in brackets as a reference, for example "This is now tracked as a fix to charging
limits (REQ-EXAMPLE-001.C2)". A **declined** comment gives the reason and, where there is one, what the reporter can
do instead. A **needs information** comment is the one question. Never mention labels, the graph engine or triage.

## Part B: author and close

Run only when the maintainer accepts the proposal, or the route is maintenance lane or requirement and the
outcome is accepted or accepted in part. Never for routing **owner**, **declined**, **already covered**, a question
or **needs information**, which only need the comment and label.

1. Author the node with `/staircase-author`: a defect goes into `DEL-MAINTENANCE` tracing to the criterion it
   restores; a new need goes to a requirement written to the project's standard (need, not mechanism; any site).
2. Post the closing comment and set the outcome label, then close the report: `gh issue comment <n> --body-file -`,
   `gh issue edit <n> --add-label "<outcome>"`, `gh issue close <n>` (leave **needs information** open).
3. Commit the graph change on a branch and open a pull request that cites the criteria; never push to `main`.

## Outcome labels

`accepted`, `accepted in part`, `reframed`, `declined`, `already covered`, `needs information`. The kind labels
`problem`, `request` and `question` come from the forms. Create the outcome labels once, and only after the owner
confirms: `gh label create "<name>" --description "<one line from the README>"` for each.

## Never

- Author anything from a report before Part A's proposal exists.
- Put a reporter's site details into the graph, a commit, a pull request or a comment.
- Cite a roadmap, epic, task or solution as a reason; cite requirements and decisions.
- Accept a request that weakens a safety rule as asked.
- Triage a security report in public: point the reporter to the private route in `SECURITY.md` and tell the maintainer.
