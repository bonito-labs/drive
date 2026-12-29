package main

const teamReadme = `# Halden

A bicycle light you can repair. Four screws, one standard cell, parts for seven years.

## Where things are

| Folder | What is in it | Ask |
|---|---|---|
| Hardware | parts list, drawings, datasheet notes | Jonas |
| Firmware | light firmware and the bench tools | Tom |
| Website | halden.bike | Tom |
| Marketing | press, emails, photography | Priya |
| Support | tickets, returns, replies | Priya |
| Testing | test plan, reports, logs | Jonas |

The [launch plan](Launch%20plan.md) is the one page that says what happens when.

## Rules

- [x] Put the date first in reports and meeting notes
- [x] One folder per supplier
- [ ] Move the 2025 material out of the way

Agents work here too. A large delete waits until one of us approves it.
`

const launchFirst = `# Launch plan

**Launch:** 2 March 2027
**Price:** €89, pre-order €79

We launch with one model, sold from our own site and through a few shops that will repair it.

## Before launch

- [ ] Tooling approved at Aveiro Moulding
- [ ] Order 2,000 cells
- [ ] Firmware feature complete
- [ ] Box copy signed off
- [ ] Pre-order page live

## Sales

Four bike shops carry Halden from the first day. Each gets a counter display and a box of spare parts.

## Numbers we watch

| Measure | Target by June |
|---|---:|
| Lights sold | 2,000 |
| Returns | under 2 % |
| Repairs done by riders | most of them |
| Support reply time | one day |

## Risks

| Risk | What we do | Owner |
|---|---|---|
| Tooling slips | Keep the 3D-printed line ready for 100 units | Jonas |
| Cell supply | Cellhaus holds 3,000 for us | Jonas |
| Dazzle rules change | Keep the reflector a separate part | Tom |
| Cash gap in April | Take 30 % deposits from shops | Ana |
`

const teamPage = `# Team

| Who | Does | Days in the workshop |
|---|---|---|
| Ana Ruiz | company, money, suppliers | Mon to Thu |
| Tom Becker | firmware and website | Mon, Wed, Fri |
| Jonas Weber | mechanics and manufacturing | every day |
| Priya Nair | riders, support, marketing | Tue to Fri |
| Mei Lin | board member, reads along | |
`

const principles = `# How we build

1. A rider with one small tool can fix it.
2. Standard parts before clever ones.
3. Print the part number on the part.
4. If we would not send it to a friend, we do not ship it.
`

const holidays = `date,who,note
2026-12-24,all,workshop closed
2027-01-04,Ana,back
2027-02-15,Jonas,at Aveiro
2027-03-29,all,Easter Monday
`

const hardwareReadme = `# Hardware

Revision C is the current body. The parts list in BOM is what we order from: change it there, not in a quote.
`

const secondSources = `part,supplier,state
body,Moldes Vouga,visit planned
strap,Webbing Co,quoted
cell,Akku Nord,samples passed
screws,Bossard,approved
`

const firmwareReadme = "# Firmware\n\nRuns on the STM32G031 on the LED board.\n\n```sh\ngo test ./...\ngo run ./cmd/flash -port /dev/tty.usbmodem14101 -image releases/halden-fw-1.0.0-rc1.bin\n```\n\nModes: low, high, group and flash. A long press locks the button for transport.\n"

const flashGo = `// Command flash writes a firmware image to a board over serial.
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	port := flag.String("port", "", "serial port of the board")
	image := flag.String("image", "", "firmware image")
	flag.Parse()
	data, err := os.ReadFile(*image)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("writing %d bytes to %s\n", len(data), *port)
}
`

const gaugeGo = `package battery

// Percent estimates the charge left from the resting voltage of one cell.
func Percent(volts float64) int {
	switch {
	case volts >= 4.15:
		return 100
	case volts <= 3.0:
		return 0
	}
	return int((volts - 3.0) / 1.15 * 100)
}
`

const modesGo = `package beam

import "time"

type Mode int

const (
	Low Mode = iota
	High
	Group
	Flash
)

// AutoOff is how long the light may lie still before it switches off.
const AutoOff = 5 * time.Minute

var lumens = map[Mode]int{Low: 120, High: 400, Group: 60, Flash: 250}

func (m Mode) Lumens() int { return lumens[m] }
`

const swiftTool = `import Foundation

struct Light: Codable {
    let serial: String
    let firmware: String
    let cellPercent: Int
}

@main
struct HaldenTool {
    static func main() throws {
        let light = Light(serial: "HL-0042", firmware: "1.0.0-rc1", cellPercent: 84)
        let data = try JSONEncoder().encode(light)
        print(String(decoding: data, as: UTF8.self))
    }
}
`

const burnIn = `"""Summarise a burn-in log: which boards failed and why."""
import sys
from collections import Counter
from pathlib import Path


def parse(path: Path) -> list[dict]:
    rows = []
    for line in path.read_text().splitlines():
        fields = dict(part.split("=", 1) for part in line.split()[2:])
        rows.append(fields)
    return rows


def main() -> None:
    rows = parse(Path(sys.argv[1]))
    failed = [r for r in rows if r["result"] != "ok"]
    print(f"{len(failed)} of {len(rows)} boards failed")


if __name__ == "__main__":
    main()
`

const interviewSummary = `# What eight riders told us

Charging is not the problem. Losing and breaking lights is.

| Want | Riders |
|---|---:|
| Replaceable battery | 6 |
| Mount that cannot be lifted off quickly | 5 |
| Auto-off | 4 |
| Dim group mode | 2 |

## What we decided

- [x] 18650 cell, not a glued pouch
- [x] Strap with a screw, not a quick release
- [x] Auto-off after the bike stands still
`

const competitors = `light,price_eur,lumens,battery_replaceable,weight_g
Lumo Commute,65,300,no,110
Nachtfalke 450,99,450,no,135
Brightpath One,49,200,no,90
Halden 400,89,400,yes,148
`

const voice = `# Voice

Write the way we talk at the bench.

- Short sentences. Say the number.
- Say "you can open it", not "user-serviceable".
- Never promise a runtime we did not measure.
`

const colourTokens = `{
  "ink": "#1d2430",
  "paper": "#f4f1ea",
  "lamp": "#e2622b",
  "glow": "#f4c15c",
  "moss": "#708a7a",
  "slate": "#5a7494"
}
`

const boxCopy = `# Box

**Front:** halden. The light you can open.

**Side:** 400 lumens. USB-C. One 18650 cell. Four screws.

**Back:** When something wears out, change that part. Part numbers are printed inside.
`

const homeTSX = `import { Hero } from "../components/Hero";

export function Home() {
  return (
    <main>
      <Hero title="A bike light you can repair" />
      <section>
        <h2>Four screws</h2>
        <p>Open it with the key in the box. Change the cell, the lens or the port board.</p>
      </section>
    </main>
  );
}
`

const pricingTSX = `import { euro } from "../lib/price";

const parts = [
  { name: "Lens", cents: 900 },
  { name: "Strap and shim set", cents: 700 },
  { name: "Spare cell 18650", cents: 1200 },
];

export function Pricing() {
  return (
    <main className="pricing">
      <h1>Pricing</h1>
      <table>
        <tbody>
          {parts.map((part) => (
            <tr key={part.name}>
              <td>{part.name}</td>
              <td>{euro(part.cents)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </main>
  );
}
`

const heroTSX = `type Props = { title: string };

export function Hero({ title }: Props) {
  return (
    <header className="hero">
      <img src="/renders/side.jpg" alt="The Halden light on a slate surface" />
      <h1>{title}</h1>
      <a className="button" href="/pricing">Pre-order for €79</a>
    </header>
  );
}
`

const siteCSS = `:root {
  --ink: #1d2430;
  --paper: #f4f1ea;
  --lamp: #e2622b;
}

body {
  margin: 0;
  background: var(--paper);
  color: var(--ink);
  font: 17px/1.55 "Inter", system-ui, sans-serif;
}

.hero img {
  width: 100%;
  border-radius: 14px;
}

.button {
  display: inline-block;
  padding: 0.6em 1.2em;
  border-radius: 999px;
  background: var(--lamp);
  color: white;
  text-decoration: none;
}
`

const pricingFirst = `# Pricing

One light, one price.

**€85**

Includes the light.

## Spare parts

| Part | Price |
|---|---:|
| Lens | €9 |
| Strap and shim set | €7 |
| Gasket set | €4 |

Ships in March.

Two year warranty.
`

const faq = `# Questions

## How long does it run?

Six hours on low, two on high, measured at 10 °C with the cell that ships in the box.

## Is it waterproof?

It passed 30 minutes of hard spray (IPX6). Close the port flap. Do not dive with it.

## Can I use my own cell?

Yes, a protected 18650 up to 69 mm long.
`

const repairPromise = `# The repair promise

For seven years after you buy it, we sell every part that wears out. The guide for each repair is free, with pictures. If a part fails in the first two years, we send it and pay the postage.
`

const assembly = `# Assembly guide

One light takes 7 minutes at a trained station.

1. Seat the O-ring in the body groove. No grease.
2. Fit the reflector, then the LED board. Two locating pins.
3. Solder the two leads to the USB board.
4. Close the lens ring by hand until it stops.
5. Drive the four T8 screws crosswise. Torque 0.4 Nm.
6. Put in a cell and run the bench test.
`

const stations = `stations:
  - name: boards
    test: flash_line.sh
    seconds: 40
  - name: body
    seconds: 180
  - name: close
    torque_nm: 0.4
    seconds: 90
  - name: bench
    test: beam and standby current
    seconds: 110
`

const testPlan = `# Test plan

Three units from every build go through all of these before the build counts.

| Test | Limit |
|---|---|
| Drop | 1.5 m, 40 times, no crack |
| Rain | IPX6 |
| Cold | starts at −20 °C |
| Vibration | clamp does not move |
| Dazzle | below the cutoff at 3 m |

A failed test stops the line until the cause is written down.
`

const pressRelease = `# Halden: a bike light made to be opened

Zürich, for release on 9 March 2027.

Most bike lights are glued shut, so a tired battery ends the whole light. Halden closes with four screws. The cell is a standard 18650, the port sits on its own board, and every part has a number and a price.

The 400 lumen light has a shaped beam that does not dazzle oncoming riders. It costs €89.
`

const returnsLog = `serial,month,part,action
HL-0012,2026-10,strap,replaced
HL-0019,2026-10,port flap,replaced
HL-0033,2026-10,lens scratch,replaced
HL-0041,2026-11,strap,replaced
HL-0057,2026-11,switches off early,firmware
HL-0064,2026-11,port flap,replaced
HL-0078,2026-11,strap,replaced
HL-0093,2026-12,strap,replaced
`

const returnsReport = `# Autumn pilot returns

Eight of 120 pilot lights came back to us with a fault.

| Part | Returns | Fix |
|---|---:|---|
| Strap | 4 | longer strap, rubber tooth |
| Port flap | 2 | tighter gasket |
| Lens | 1 | pulp tray holds the lens clear |
| Firmware | 1 | auto-off now waits for real stillness |

No body cracked and no cell failed. The strap is the part to watch, so I suggest adding a strap pull test to the test plan.

Read from the returns log and the test plan.
`

const releaseNotes = `# Firmware 1.0

- Group mode at 60 lumens
- Switches off after the bike has stood still
- Low battery warning at 15 %
- Long press locks the button for transport
`

const mondaySummary = `# For Monday

## Done this week

- Release candidate 1 is on the bench lights
- Six shops confirmed
- Pricing page has the spare cell

## Needs a decision

1. Approve or refuse the removal of the old landing page.
2. Pick one of the two versions of the launch plan: the order line for cells differs.
3. Look at the shorter onboarding emails.
`

var datasheetPages = [][]string{
	{"Front light for bicycles, repairable", "", "Light output: 400 lm high, 120 lm low, 60 lm group", "Beam: shaped, with a cutoff for oncoming riders", "Runtime: 2 h high, 6 h low", "Cell: 18650, 3350 mAh, replaceable", "Charging: USB-C, about 4 h from empty", "Weather: IPX6", "Weight: 148 g with cell and strap"},
	{"Parts you can change", "", "HL-CELL   Cell 18650", "HL-LENS   Lens", "HL-PCB-USB   USB-C board", "HL-STRAP   Strap", "HL-ORING   O-ring set", "", "Tool needed: T8 Torx key, in the box", "Spare parts sold for seven years"},
}

var onePager = [][]string{
	{"A bicycle light you can repair", "", "Most lights are glued shut. When the battery tires, the light is waste.", "Halden closes with four screws and runs on a standard cell.", "", "For shops", "Spare parts on the counter bring riders back.", "A repair takes five minutes and one small tool.", "35 % margin from 10 units.", "", "Price: EUR 89. Ships from 9 March 2027.", "Contact: ana@halden.bike"},
}

const budget = `line,q1,q2,q3,q4,owner
Tooling,8400,0,0,3000,Jonas
Components,31000,42000,38000,45000,Jonas
Salaries,86000,86000,88000,88000,Ana
Workshop rent,4350,4350,4350,4350,Ana
Marketing,9000,6000,4000,11000,Priya
Certification,5200,0,0,0,Tom
Shipping,2100,6400,5900,8200,Priya
Contingency,6000,6000,6000,6000,Ana
`
