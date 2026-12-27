# solcharge

solcharge is a small program that runs your EV charger and other household loads on your own surplus solar power.

[![Checks](https://github.com/Resident-X/solcharge/actions/workflows/ci.yml/badge.svg)](https://github.com/Resident-X/solcharge/actions/workflows/ci.yml)

It is for people with solar who want to use more of it, and their installers.

## Status

> [!IMPORTANT]
> **No real charger or heater has been controlled yet**, though it has run at a real site with simulated loads. You can
> [try it with simulated devices](docs/SETUP.md#step-4-try-it-with-simulated-devices) first.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/card-dark.png">
  <img alt="The solcharge card with simulated data at 13:30: 7.7 kW of solar, a charger running at 5.2 kW and a water heater running at 2.0 kW, each with its reason." src="docs/images/card-light.png" width="512">
</picture>

*The card, on simulated data.*

## What it does

- **Follows the sun.** Your charger's power rises and falls with the surplus.
- **You set the order.** Choose which load is served first, or split the surplus between loads by percent.
- **Deadlines.** Ask for an amount of energy by a time. It uses the grid when the sun will not be enough, though
  limits or faults can still make it miss.
- **Override when you need to.** Force a run or stop a load from Home Assistant.
- **Says why.** Each load shows its state, its power and a reason.
- **Errs on the low side.** A load is never started or raised on an old or missing reading it needs.

## How it works

solcharge reads your grid power, and your solar power if you have it, from your MQTT broker. It decides what each
load may draw, tells the load, and reports to Home Assistant.

```mermaid
flowchart LR
  meter[Grid meter and solar] -- MQTT --> solcharge
  solcharge -- OCPP --> charger[EV charger]
  solcharge -- MQTT --> other[Other devices]
  solcharge <-->|MQTT| ha[Home Assistant]
```

A simulated sunny day: the water heater is served first, and the charger takes what is left, when that is enough.

<img alt="Animation of the card with simulated data from 08:30 to 17:30: solar rises, dips behind clouds and falls, and the charger's power follows it while the water heater runs until the sun is nearly gone." src="docs/images/day.gif" width="512">

## What you need

- Solar, and a meter that publishes your grid power to an MQTT broker, in W or kW, every few seconds. The setup
  example treats a reading over a minute old as stale. A solar reading is optional. A site battery, if you have one,
  must publish its power as often.
- A Linux computer on amd64 (x86-64) that stays on.
- Home Assistant, to see and control it.
- A correctly rated installation and the loads you want to control.

## What it works with

- **EV chargers** that speak OCPP 1.6J, report their power draw and accept charging profiles (smart charging). The built-in driver is
  **single-phase**, for 230 V supplies and chargers with one socket.
  - It needs about 1.4 kW (6 A) to charge. Below that it pauses. For a car that will not wake from a
    pause, a setting holds it at that minimum instead, so with no surplus it draws 1.4 kW from the grid or your battery.
    **Known fault:** with that setting, a load ranked above the charger can also stay on, running from the grid.
  - You point the charger at solcharge, in place of its maker's service, over an unencrypted `ws://` link.
- **Other loads**, on/off or adjustable, such as a heat pump water heater. You describe the device's MQTT topics in a
  [device profile](docs/SETUP.md#device-profiles-and-the-schemas). The device must report its state and power
  draw every few seconds (the draw can come from a separate topic, such as a meter's), and needs a fail-safe of its own that it reports as armed. No profiles for real products are included.
- **A site battery**, which solcharge **measures and never commands**. So it cannot stop your battery discharging.
  A forced run (scheduled ones too), a deadline about to be missed, and a minimum draw or deadline you let use the
  battery can all run from it.

Each load must pass a commissioning check, which you start, before solcharge turns it up.

## How to try it

No hardware needs fitting. [Step 4 of the setup guide](docs/SETUP.md#step-4-try-it-with-simulated-devices) runs a
steady made-up house load and sun against a simulated charger, so you will not see the changing day pictured above.
It needs steps 1 to 3 first. The first check takes about
five minutes. Without a broker there is no Home Assistant view, only the log.

## Safety and no warranty

This software controls high-power loads. It is licensed under the Apache License 2.0 ([`LICENSE`](LICENSE)) and
comes with **no warranty and no liability**, as that licence says. It does not command a load above the limits in
your configuration file. When a reading it relies on is old or missing, a load is not started or raised. A running load drops to its
lowest level or off, or keeps a minimum draw you have guaranteed it. None of that replaces
a correctly rated installation, your own protective devices or a qualified electrician. Commission each load and
confirm its fail-safe before relying on it.

## What it does not do yet

- Three-phase loads, or watching each phase of a three-phase supply.
- Solar forecasts.
- Time-of-use tariffs. It does not move charging to cheap hours.
- Run on ARM boards such as a Raspberry Pi: no ARM build is released.
- Promise zero grid import. It reacts to readings, so a passing cloud can cost a little.

## Documentation

- [Setup guide](docs/SETUP.md): download, install, configure and commission.
- [MQTT reference](docs/MQTT.md): every topic.
- [State file](docs/STATE.md): what is kept across a restart.
- [Releases](https://github.com/Resident-X/solcharge/releases).

## Reporting

Use the forms under **Issues**. Leave out anything that identifies your site, such as addresses, hostnames,
serial numbers or passwords.

Report a security problem privately, never as an issue: see [`SECURITY.md`](.github/SECURITY.md).

**Pull requests are not accepted yet**, because the tool that plans the changes is not yet public.

<details>
<summary>What happens to a report</summary>

Each report is closed with an outcome and the reason:

- **accepted**: it will be taken up.
- **accepted in part**: part of it will be taken up, and the reply says why not the rest.
- **reframed**: the need differs from what was asked.
- **declined**: it does not fit the direction, suits only one site, or would weaken a safety rule.
- **already covered**: it exists or is planned.
- **needs information**: the only outcome that stays open, with a specific question.

</details>

## Build and test

`go test -short ./...` runs every fast test. See [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md).

## Licence

[Apache License 2.0](LICENSE).
