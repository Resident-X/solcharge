# solcharge

solcharge is a small program that runs your EV charger and other household loads on your own surplus solar power.

[![Checks](https://github.com/Resident-X/solcharge/actions/workflows/ci.yml/badge.svg)](https://github.com/Resident-X/solcharge/actions/workflows/ci.yml)

It is for people with solar who want to use more of it, and for the installers who set it up for them.

## Status

> [!IMPORTANT]
> **No real charger or heater has been controlled yet.** The system has run at a real site, but with simulated loads.
> Treat it as early software: you can [try it with simulated devices](docs/SETUP.md#step-4-try-it-with-simulated-devices)
> first.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/card-dark.png">
  <img alt="The solcharge card with simulated data at 13:30: 7.7 kW of solar, a charger running at 5.2 kW and a water heater running at 2.0 kW, each with its reason." src="docs/images/card-light.png" width="512">
</picture>

*The Home Assistant card, on simulated data.*

## What it does

- **Follows the sun.** Your charger's power rises and falls with the surplus.
- **You set the order.** Choose which load is served first, or split the surplus between loads by percent.
- **Deadlines.** Ask for an amount of energy by a time. It uses the grid when the sun will not be enough.
- **Override when you need to.** Force a run or stop a load from Home Assistant.
- **Says why.** Each load shows its state, its power and a reason.
- **Errs on the low side.** Old or missing readings never start or raise a load.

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

Here is a simulated sunny day with a charger and a water heater. The heater is served first. The charger takes what
is left.

<img alt="Animation of the card with simulated data from 08:30 to 17:30: solar rises, dips behind clouds and falls, and the charger's power follows it while the water heater runs." src="docs/images/day.gif" width="512">

## What you need

- Solar, and a meter that publishes your grid power to an MQTT broker, in W or kW. A solar reading is optional.
- A Linux computer on amd64 (x86-64) that stays on. solcharge is one program with nothing else to install.
- Home Assistant, to see and control it.
- A correctly rated installation and the loads you want to control.

## What it works with

- **EV chargers** that speak OCPP 1.6J and accept charging profiles (smart charging). The built-in driver is
  **single-phase**.
- **Other loads**, on/off or adjustable, such as a heat pump water heater. You describe the device's MQTT topics in a
  [device profile](docs/SETUP.md#device-profiles-and-the-schemas). The device needs a fail-safe of its own and must
  report that it is armed.
- **A site battery**, which solcharge **measures and never commands**. Your battery's own controller stays in charge.

Each load must pass a commissioning check, which you start, before solcharge turns it up. The check confirms the
load's fail-safe.

## How to try it

No hardware needs fitting. [Step 4 of the setup guide](docs/SETUP.md#step-4-try-it-with-simulated-devices) runs a
made-up house and sun against a simulated charger. It needs the program and a configuration file from steps 1 to 3.
The first check takes about five minutes.

## Safety and no warranty

This software controls high-power loads. It is licensed under the Apache License 2.0 ([`LICENSE`](LICENSE)) and
comes with **no warranty and no liability**, as that licence says. It does not command a load above the limits in
your configuration file, and when something is uncertain the load falls to its minimum or off. None of that replaces
a correctly rated installation, your own protective devices or a qualified electrician. Commission each load and
confirm its fail-safe before relying on it.

## What it does not do yet

- Three-phase loads.
- Solar forecasts.
- Time-of-use tariffs. It assumes one import price and one export price.
- Run on ARM boards such as a Raspberry Pi. Only Linux amd64 is released.
- Promise zero grid import. It reacts to readings, so a passing cloud can cost a little.

## Documentation

- [Setup guide](docs/SETUP.md): download, install, configure and commission.
- [MQTT reference](docs/MQTT.md): every topic.
- [State file](docs/STATE.md): what is kept across a restart.
- [Releases](https://github.com/Resident-X/solcharge/releases).

## Reporting

Use the forms under **Issues**: a problem, a request or a question. Say what you were trying to do and what got in
your way. Leave out anything that identifies your site, such as addresses, hostnames, serial numbers or passwords.

Report a security problem privately, never as an issue: see [`SECURITY.md`](.github/SECURITY.md).

**Pull requests are not accepted yet.** Changes are planned and proven through a requirement graph whose engine is
not yet public.

<details>
<summary>What happens to a report</summary>

Each report is judged for the need behind it and closed with an outcome and the reason:

- **accepted**: it will be taken up.
- **accepted in part**: part of it will be taken up, and the reply says why not the rest.
- **reframed**: the need differs from what was asked, and the reply says what will be done.
- **declined**: it does not fit the direction, suits only one site, or would weaken a safety rule.
- **already covered**: it exists or is planned, and the reply points to it.
- **needs information**: the only outcome that stays open, with a specific question.

</details>

## Build and test

With the Go toolchain alone, `go test -short ./...` runs every fast test. See
[`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md).

## Licence

[Apache License 2.0](LICENSE).
