# Home Assistant walk of both roles' journeys (SOL-HA-JOURNEY-WALK.C4)

One-off demonstration on a throwaway Home Assistant 2026.12.2 (container) against `solcharge simulate`, a scripted
two-load site: a simulated charger and a simulated hot-water heater driven by the generic device profile. The card is
the release candidate's (`task release`, `dist/release/solcharge-card.js`), added as a dashboard resource. Run on
19 Dec 2026, 22:00 to 22:39 local time, from branch `req/SOL-HA-JOURNEY-WALK/journey-walk` at commit 6063086, with the
binary built from that commit. The owner is a Home Assistant administrator; the member is a non-admin user.

Every step below was taken in the Home Assistant UI: the card, and for steps 9, 10 and 26 to 28 Home Assistant's own
pages (Developer tools, an entity's page). No command line was used and no file was edited during the journeys.

The standing policy at start, from the configuration: both loads all day; the heater first with a 3 kWh target; the
charger second with no target; forced runs on the charger up to 4.6 kW.

| # | Who | Step | Observed | Image |
|---|---|---|---|---|
| 1 | owner | Open the dashboard and the charger row | Exporting and Surplus tiles; the charger's Demand, Used today, Used in total, This session | 01 |
| 2 | owner | Standing policy | Priority list, the charger and heater in a share group at 70/30 (an earlier accepted change, see notes), up/down arrows, "in share group" | 02 |
| 3 | owner | Leave the share group, move the heater up | Heater first, charger second, "join share group" offered | 03 |
| 4 | owner | Join the share group, set the heater to 60 | The charger becomes 40; the shares are percents summing to 100 | 04 |
| 5 | owner | Save, then Confirm | Preview "With this standing policy, 1 of 1 expected to miss today.", then "Standing policy saved." (the same screens as 06 and 07) | - |
| 6 | owner | Reopen, leave the group, move the heater up, Save, Confirm | "Standing policy saved."; the heater stands first, alone | 05 |
| 7 | owner | Reopen (the heater is still first), join the share group, heater 60, Save | Preview "With this standing policy, 1 of 1 expected to miss today." with Cancel and Confirm | 06 |
| 8 | owner | Confirm, then reopen | "Standing policy saved." (07). On reopening, the group lists the charger (40) before the heater (60): the order inside the group is not kept (see notes) | 07, 08 |
| 9 | owner | Publish an invalid policy (a 500 kWh target) with Home Assistant's MQTT publish action (Developer tools, Actions) | Refused, each problem named: "demands[0]: target 500 kWh is outside 0 to 100 kWh, above zero" and the priority entry that names that demand. The previous policy stayed in force. Read in the Latest answers entity (Developer tools, States) | 09 |
| 10 | owner | Publish a policy whose charger forced-run limit is 99 kW, then start a 99 kW forced run from the card | The policy was accepted (see notes). The forced run was refused on the card: "Forced run power 99 kW is above the charger's 7.36 kW limit." The owner then restored the 4.6 kW limit the same way | 10 |
| 11 | member | Session target 10 kWh, ready by 22:25, Set | Preview "Will miss the 22:25 deadline. 10 kWh expected by 05:20 on Sun 20 Dec. Needs grid import now." | 11 |
| 12 | member | Confirm | "Target set."; progress "by 22:25 · late"; the alert "Charger will miss its 22:25 deadline today."; the charger then drew 7.4 kW with the site importing 4.3 kW | 12 |
| 13 | member | Forced run 60 min at 6 kW, Start | Refused: "Forced run power 6 kW is above the charger's 4.6 kW limit." | 13 |
| 14 | member | Forced run 60 min at 4.6 kW, Start | Preview "Runs at 4.6 kW for 1 h, until 23:13." | 14 |
| 15 | member | Confirm | "Forced run started."; the reason reads "A one-off request sets the load. It holds until 23:13 today or the session ends."; the charger then drew 4.6 kW | 15 |
| 16 | member | Cancel forced run | Preview "Withdraws the forced run. A one-off target of 10 kWh stays in force. The standing demand "charge" then governs the load." | 16 |
| 17 | member | Confirm | "Forced run cancelled." | 17 |
| 18 | member | Stop | Preview "Stops now." | 18 |
| 19 | member | Confirm | "Stopped."; state off; "Stopped at the household's request. It holds until its session ends or it is withdrawn."; Resume offered; the alert cleared; Last deadline "Missed, 9.5 kWh short" (see notes) | 19 |
| 20 | member | Resume | Preview "Withdraws the stop. The standing demand "charge" then governs the load." | 20 |
| 21 | member | Confirm | "Resumed."; the stop had also ended the one-off target | 21 |
| 22 | member | Session target 10 kWh, ready by 22:30, Set, Confirm | Preview "Will miss the 22:30 deadline. … Needs grid import now.", then the target was set | - |
| 23 | owner | Open the dashboard | The live alert "Charger will miss its 22:30 deadline today." on the charger's row; "Today's plan: 2 off track" | 22 |
| 24 | owner | Alert history | "Charger will miss its 22:25 deadline today.", cleared 22:14 | 23 |
| 25 | owner | Review energy: the charger's and the heater's rows | Charger: Used today 0.6 kWh, 64% from solar; Used in total 0.6 kWh, 64% from solar; This session; Last deadline "Missed, 9.5 kWh short" in red (24). Heater: Used today and Used in total 0.2 kWh, 92% from solar, and no Last deadline line, as it has no deadline outcome (25) | 24, 25 |
| 26 | owner | After 22:30, then unplug | "24% of 10.0 kWh by 22:30 · overdue" (26). After the vehicle was unplugged with its Vehicle connected switch (the simulator's control, on the entity's page): Last session 2.4 kWh, 50% from solar; Used in total 2.4 kWh, 50% from solar; Last deadline "Missed, 7.8 kWh short" (27) | 26, 27 |
| 27 | owner | Plug the vehicle back in; session target 0.2 kWh, ready by 23:00, Set | Preview "Will meet the 23:00 deadline. 0.2 kWh expected by 22:41." (no grid line); confirmed | 28 |
| 28 | owner | Target reached at 22:38, vehicle unplugged | State "reached"; Last deadline "Met" | 29 |

Every action showed its preview before it was confirmed, and each was reached in at most three steps from the load's
row.

## Notes: what could not be shown, and what looked wrong

- **Stale card on first load.** The first attempt at steps 1 to 9 ran on an older card the browser had cached for the
  same address (`/local/solcharge-card.js`, served from cache, without the "Used in total" line). The resource was
  changed to `/local/solcharge-card.js?v=14153` (as `docs/SETUP.md` advises for an update), Home Assistant restarted,
  the fresh card confirmed loaded, and every step above was taken again on it. The 70/30 share group in image 02 is
  that first attempt's accepted change.
- **A load that stops responding** was not shown: the simulator has no control for it. The alert shown is the real
  deadline-miss alert raised by the member's tight target.
- **A deadline passing during a session does not record its outcome at once.** The 22:30 outcome was recorded only
  when the session ended (the vehicle unplugged at 22:31); between 22:30 and the unplug the card showed "overdue" and
  the alert still read "will miss its 22:30 deadline today". The unplug used the simulator's Vehicle connected switch.
- **A stop records the deadline as missed before the deadline** (step 19): the stop at 22:14 ended the target and the
  outcome reads "Missed. The 10 kWh target was 9.549442425158011 kWh short at its deadline, 22:25 on 19 Dec." The
  outcome's words carry the unrounded figure (the card rounds it to 9.5) and give "The load is at its full draw." as
  the cause for a load the member had stopped.
- **The order inside a share group is not kept** (step 8): the card sent the group heater first; the policy in force
  lists the charger first, so the editor reopens in a different order from the one the owner saved.
- **A policy whose forced-run limit is above the load's hard limit is accepted** (step 10). The hard limit still holds
  when a forced run is asked for, but the set-policy journey's extension says such a change is refused.
- **The refusal's second reason is indirect** (step 9): with the demand's target invalid, the priority entry is
  reported as naming a demand that does not exist, though it is in the same document.
- **"Waiting for every load's own measurement first."** was the reason on both loads for most of the run, also while
  the charger ran at 7.4 kW on its target. After the resume (step 21) the charger stayed held at 0 W while the site
  exported 3.1 kW and the Surplus tile read 3.6 kW, and the site's missed-surplus count kept rising.
- **The expected completion ignores the grid the target may use**: with the charger drawing 7.36 kW, "10 kWh expected
  by 05:20" (step 11) and "done about Sun 04:01" with 7.6 kWh left (step 26) are hours later than that draw implies.
- **Card wording and layout:** "This session 0.4 kWh so far, 68% from solar" wraps with "solar" alone on a line in
  the third column; after a target ends the Session target fields keep the old values (10, 10:25 pm), which can read
  as a target still set; an unplugged vehicle reads "The load is not available, so it stays off."; the heater row
  offers "Clear target" for its standing demand's target (not tried). "Used in total" equals "Used today" here
  because the whole history is from this one evening.
