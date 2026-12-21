# Home Assistant walk of the card (SOL-HA-CARD.C1, C2)

One-off demonstration on a throwaway Home Assistant 2026.12 against `solcharge simulate`, a scripted two-load site
(a simulated charger and a simulated hot-water heater). Run on 19 Dec 2026 from branch `req/SOL-HA-CARD/ha-card-layout`.
The member is a non-admin Home Assistant user; the owner is an administrator.

| # | Who | Step | Observed | Image |
|---|---|---|---|---|
| 1 | member | Open the charger row | Session target, forced run, Stop; the policy button is absent and a line says only an administrator can change it | 01 |
| 2 | member | Start (60 min at 7 kW) | Preview "Runs at 7 kW for 1 h, until 18:05." with Cancel and Confirm | 02 |
| 3 | member | Confirm | "Forced run started." The charger draws 7.0 kW. Latest answers shows the answer | 03 |
| 4 | member | Cancel forced run | Preview "Withdraws the forced run." then the demand governs the load | 04 |
| 5 | member | Confirm | "Forced run cancelled." | 05 |
| 6 | member | Stop | Preview "Stops now." | 06 |
| 7 | member | Confirm | "Stopped." The load reads off, 0 W; Resume is offered | 07 |
| 8 | member | Start again on the final build | Reason reads "It holds until 19:20 today or the session ends." | 08 |
| 9 | owner | Standing policy | Priority list with up and down arrows and "join share group" | 09 |
| 10 | owner | Move the charger up, join the share group | Shares are percents, 50 and 50 | 10 |
| 11 | owner | Set the charger to 70, Save | The heater becomes 30. Preview "With this standing policy, 2 of 2 expected to miss today." | 11 |
| 12 | owner | Confirm | "Standing policy saved." The plan entity then lists both demands in one share group at 70 and 30 | 12 |
| 13 | owner | Publish a policy with a share of 0 and a demand that does not exist | Refused, both reasons named; the answer is in Latest answers (answer text only, no image) | - |
| 14 | any | Stop the program | Every site tile, alerts, the plan and both loads read "unavailable"; no figure is shown as current | 13 |

| 15 | member | Session target 5 kWh, ready by 20:30, Set | Preview "Will miss the 20:30 deadline. 5 kWh expected by 21:45. Needs grid import now." | 14 |
| 16 | member | Confirm | "Target set." The progress line reads "5.0 kWh by 20:30" | 15 |
| 17 | any | One load unreachable and one site measurement stale while the rest stays live | The heater and Surplus read "unavailable"; Importing and the charger stay live with figures | 16 |

Every action showed its preview before it was confirmed, and each was reached in at most three steps from the load's
row.

Step 17 was made by publishing the retained "offline" availability the program publishes for an unreachable load and a
stale measurement, because the simulator has no control for either. Step 14 stopped the whole program instead.

## Forced run for an amount of energy (JRN-OVERRIDE-001.C6, OBL-USABILITY-001.C6)

The same kind of throwaway Home Assistant 2026.12 against `solcharge simulate`, on 21 Dec 2026 from branch
`req/SOL-MAINT-CARD-FORCED-RUN-BY-ENERGY/card-forced-run-energy`. This site has one load: the example charger,
simulated. The member is a non-admin Home Assistant user. The browser was driven by script, and each line in the
Observed column is the card's own text, read back from the page.

| # | Who | Step | Observed | Image |
|---|---|---|---|---|
| 18 | member | Open the charger row | Forced run reads "for 60 min at … kW, Start", with the unit shown as a choice | 17 |
| 19 | member | Choose kWh beside the forced run's field | The same field now takes kWh, empty and ready to type. Session target and Stop stay where they were | 18 |
| 20 | member | Start with no amount (at 7 kW) | "A forced run for energy needs an amount above 0 kWh, so it was not sent." No command was sent | 19 |
| 21 | member | OK, 5 kWh at 7 kW, Start | Preview "Runs at 7 kW until 5 kWh is delivered." with Cancel and Confirm | 20 |
| 22 | member | Confirm | "Forced run started." Cancel forced run is offered in the row | 21 |
| 23 | member | Cancel forced run, Confirm | "Forced run cancelled." | - |
| 24 | member | The load's own view with kWh chosen, at phone width (390 px) and desktop width (1280 px), in light and dark | The forced run sits on the load's view with its min or kWh choice in place of the unit. That choice is the only control added, and no other action moves | 22-25 |
