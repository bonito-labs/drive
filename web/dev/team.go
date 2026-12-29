package main

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// The "team" seed is the drive of a small company that makes Halden, a
// repairable bicycle light.

const (
	teamSpan   = 185 * 24 * time.Hour
	day        = 24 * time.Hour
	launchPath = "Launch plan.md"
	pricePath  = "Website/content/pricing.md"
	draftName  = "Shorter onboarding emails"
	reportPath = "Support/Reports/Autumn pilot returns.md"
)

// change makes one op against the drive as it is when the commit is made.
type change func(writer) api.Op

func put(path, data string) change { return func(w writer) api.Op { return w.put(path, data) } }

func del(path string) change { return func(w writer) api.Op { return w.remove(path) } }

// edit replaces pairs of old and new text in what is at path.
func edit(path string, pairs ...string) change {
	return func(w writer) api.Op {
		text := check(readAll(w.drive, path))
		for i := 0; i < len(pairs); i += 2 {
			if !strings.Contains(text, pairs[i]) {
				panic(fmt.Sprintf("%s has no %q", path, pairs[i]))
			}
			text = strings.Replace(text, pairs[i], pairs[i+1], 1)
		}
		return w.put(path, text)
	}
}

type event struct {
	ago time.Duration
	do  func()
}

type team struct {
	*seeder
	start   time.Time
	secrets map[string]string
	events  []event
}

// at plans a commit by who in a drive, some time before now.
func (t *team) at(ago time.Duration, who, drive, message string, changes ...change) {
	t.after(ago, func() { t.commit(who, drive, message, nil, changes...) })
}

func (t *team) after(ago time.Duration, do func()) { t.events = append(t.events, event{ago, do}) }

func (t *team) commit(who, drive, message string, reads []string, changes ...change) {
	w := t.writer(t.secrets[who], drive)
	req := api.CommitRequest{Key: api.NewKey(), Message: message}
	if session, ok := sessions[who]; ok {
		req.Session = session
	}
	for _, path := range reads {
		e := check(w.drive.Stat(context.Background(), path))
		req.Reads = append(req.Reads, api.Read{ID: e.ID, Rev: e.Rev})
	}
	for _, c := range changes {
		req.Ops = append(req.Ops, c(w))
	}
	check(w.drive.Commit(context.Background(), req))
}

func (t *team) run() {
	slices.SortStableFunc(t.events, func(a, b event) int { return int(b.ago - a.ago) })
	for _, e := range t.events {
		t.clock.set(t.start.Add(-e.ago))
		e.do()
	}
}

var sessions = map[string]string{"claude": "claude-7d41", "codex": "codex-b09e", "cursor": "cursor-52ac"}

// team fills three drives and returns the id of the main one, and what -busy does.
func (sd *seeder) team(account api.Account, owner string, ana, mei api.User) (string, func(int)) {
	ctx := context.Background()
	t := &team{seeder: sd, start: time.Now(), secrets: map[string]string{"ana": owner}}
	people := map[string]api.User{"ana": ana, "mei": mei}
	for _, p := range [][3]string{{"tom", "Tom Becker", "Tom's ThinkPad"}, {"jonas", "Jonas Weber", "Jonas's MacBook"}, {"priya", "Priya Nair", "Priya's laptop"}} {
		people[p[0]] = sd.person(p[1])
		t.secrets[p[0]] = sd.token(people[p[0]].ID, p[2], api.DeviceToken)
	}
	for _, a := range [][3]string{{"claude", "ana", "Claude"}, {"codex", "tom", "Codex"}, {"cursor", "jonas", "Cursor"}} {
		t.secrets[a[0]] = sd.token(people[a[1]].ID, a[2], api.AgentToken)
	}
	drive := func(name string, editors ...string) string {
		id := check(account.CreateDrive(ctx, name)).ID
		for _, who := range editors {
			must(account.SetMember(ctx, id, people[who].ID, api.Editor))
		}
		must(account.SetMember(ctx, id, mei.ID, api.Viewer))
		return id
	}
	halden := drive("Halden", "tom", "jonas", "priya")
	finance := drive("Finance", "priya")
	clients := drive("Clients", "tom", "priya")

	t.history(halden)
	t.office(finance, clients)
	t.recent(halden)
	t.run()
	sd.clock.release()
	return halden, t.busy(halden)
}

// history is the six months up to yesterday.
func (t *team) history(halden string) {
	d := func(days float64) time.Duration { return time.Duration(days * float64(day)) }
	date := func(days float64) string { return t.start.Add(-d(days)).Format(time.DateOnly) }
	batch := func(days float64, who, message string, files map[string]string) {
		var changes []change
		paths := make([]string, 0, len(files))
		for path := range files {
			paths = append(paths, path)
		}
		slices.Sort(paths)
		for _, path := range paths {
			changes = append(changes, put(path, files[path]))
		}
		t.at(d(days), who, halden, message, changes...)
	}

	batch(181, "ana", "Start the Halden drive", map[string]string{
		"README.md": teamReadme, launchPath: launchFirst, "Team.md": teamPage,
		"Company/Principles.md": principles, "Company/Holidays 2026–2027.csv": holidays,
	})
	batch(172, "jonas", "First enclosure sketches and parts list", map[string]string{
		"Hardware/BOM/Parts list.csv": partsList(), "Hardware/BOM/Second source candidates.csv": secondSources,
		"Hardware/README.md": hardwareReadme,
		"Hardware/Enclosure/CAD/Revision A/Notes on revision A.md":             "# Revision A\n\nThe first printed body. The wall at the clamp is 1.6 mm and cracked after forty drops, so revision B thickens it to 2.4 mm.\n",
		"Hardware/Enclosure/CAD/Revision B/Notes on revision B.md":             "# Revision B\n\nClamp wall 2.4 mm. Lens seat moved back 0.8 mm so the gasket is no longer pinched.\n",
		"Hardware/Enclosure/CAD/Revision C/Exports/halden-body-rev-c.step":     stepFile("halden body revision C"),
		"Hardware/Enclosure/CAD/Revision C/Exports/halden-lens-ring.step":      stepFile("halden lens ring"),
		"Hardware/Enclosure/CAD/Revision C/Exports/Drawings/body-section.svg":  blocks("Body section", "Lens ring", "Reflector", "LED board", "Cell 18650", "USB-C board", "End cap"),
		"Hardware/Enclosure/CAD/Revision C/Exports/Drawings/clamp-section.svg": blocks("Handlebar clamp", "Strap", "Shim 22.2", "Shim 25.4", "Shim 31.8"),
		"Hardware/Electronics/Power tree.svg":                                  blocks("Power tree", "USB-C 5 V", "Charger", "Cell 18650", "Protection", "Buck 3.3 V", "LED driver"),
	})
	sheets := map[string]string{}
	for _, p := range [][4]string{
		{"LED XP-L2 cool white", "Forward voltage 2.95 V at 1 A", "Luminous flux 410 lm at 1 A", "Keep the junction below 105 °C"},
		{"Charger IC BQ24074", "Input 4.35 to 10.2 V", "Charge current set to 1.0 A by R7", "Thermal regulation starts at 125 °C"},
		{"Protection IC DW01A", "Over-discharge cut at 2.4 V", "Over-charge cut at 4.3 V", "Release needs the charger connected"},
		{"MCU STM32G031", "64 kB flash, 8 kB RAM", "Stop mode draws 3 µA with RTC", "Programmed over SWD pads on the LED board"},
		{"Cell INR18650-35E", "3350 mAh nominal", "Max continuous discharge 8 A", "Ship at 30 % charge, UN 38.3 report on file"},
		{"USB-C receptacle GCT USB4105", "Rated 10,000 mating cycles", "Through-hole shell tabs, so it survives a tug", "Replace the whole daughter board, not the part"},
		{"Ambient light sensor LTR-303", "I2C at address 0x29", "0.01 to 64k lux", "Sits behind the status window"},
		{"Accelerometer LIS2DW12", "Wake-on-motion at 0.8 µA", "Used to switch off after three minutes still", "Mounted flat, Z axis up"},
	} {
		sheets["Hardware/Electronics/Datasheets/"+p[0]+" – notes.md"] = fmt.Sprintf("# %s\n\n- %s\n- %s\n- %s\n\nChecked against the maker's datasheet before ordering.\n", p[0], p[1], p[2], p[3])
	}
	batch(165, "jonas", "Notes on the parts we picked", sheets)
	batch(158, "tom", "Firmware skeleton", map[string]string{
		"Firmware/README.md": firmwareReadme, "Firmware/go.mod": "module halden.bike/firmware\n\ngo 1.23\n",
		"Firmware/cmd/flash/main.go": flashGo, "Firmware/internal/battery/gauge.go": gaugeGo,
		"Firmware/internal/battery/curve.csv": dischargeCurve(), "Firmware/internal/beam/modes.go": modesGo,
		"Firmware/macos/HaldenTool/Sources/HaldenTool.swift": swiftTool,
		"Firmware/macos/HaldenTool/Package.swift":            "// swift-tools-version: 5.10\nimport PackageDescription\n\nlet package = Package(name: \"HaldenTool\", platforms: [.macOS(.v14)], targets: [.executableTarget(name: \"HaldenTool\", path: \"Sources\")])\n",
		"Firmware/releases/halden-fw-0.9.2.bin":              string(binaryData()),
		"Firmware/releases/halden-fw-1.0.0-rc1.bin":          string(binaryData()[:64<<10]),
		"Tools/burn_in_report.py":                            burnIn,
		"Tools/requirements.txt":                             "pyserial==3.5\nrich==13.7\n",
		"Tools/flash_line.sh":                                "#!/bin/sh\n# Flash every board on the bench and log the result.\nset -eu\nfor port in /dev/tty.usbmodem*; do\n  go run ./cmd/flash -port \"$port\" -image releases/halden-fw-1.0.0-rc1.bin | tee -a flash.log\ndone\n",
		"Tools/label_print.sh":                               "#!/bin/sh\nset -eu\nawk -F, 'NR>1 {print $1}' \"$1\" | xargs -n1 -I{} lp -d zebra {}.zpl\n",
	})
	research := map[string]string{}
	for i, r := range [][3]string{
		{"commuter, Zürich", "charges at the office, never at home", "lost two lights to quick-release mounts"},
		{"courier, Utrecht", "rides 9 hours a day in winter", "wants to swap the cell at lunch"},
		{"parent with cargo bike, Bristol", "forgets the light is on", "asked for auto-off and got excited"},
		{"student, Lyon", "bought three cheap lights in a year", "would pay more if the battery could be replaced"},
		{"touring rider, Porto", "charges from a dynamo hub", "needs the port to take a slow source"},
		{"shop mechanic, Kraków", "opens lights to fix them", "hates glued bodies"},
		{"night-shift nurse, Gdańsk", "rides at 06:00 on unlit paths", "wants a beam that does not dazzle walkers"},
		{"Zoë, road club captain", "rides in groups", "asked for a dim group mode"},
	} {
		research[fmt.Sprintf("Research/Interviews/Interview %02d – %s.md", i+1, r[0])] = fmt.Sprintf("# Interview: %s\n\nRecorded %s by Priya.\n\n## What they do now\n\nThey said the rider %s.\n\n## What hurts\n\nThe person %s.\n\n## Follow up\n\n- [ ] Send the beta invite\n- [x] Add to the research sheet\n", r[0], date(150-float64(i)*4), r[1], r[2])
	}
	research["Research/Interview summary.md"] = interviewSummary
	research["Research/Competitors.csv"] = competitors
	batch(140, "priya", "Eight rider interviews", research)
	batch(122, "priya", "Brand basics", map[string]string{
		"Design/Brand/Voice.md": voice, "Design/Brand/Colour tokens.json": colourTokens,
		"Design/Brand/Logo/halden-wordmark.svg": wordmark("#1d2430", "#f4f1ea"), "Design/Brand/Logo/halden-wordmark-dark.svg": wordmark("#f4f1ea", "#1d2430"),
		"Design/Brand/Colour study.png": colourStudy(), "Design/Packaging/Box copy.md": boxCopy,
		"Design/Packaging/Dieline notes.md": "# Dieline\n\nOuter box 148 × 62 × 62 mm, 350 gsm recycled board, one colour print plus spot orange. No plastic window. The cell sits in its own moulded pulp tray.\n",
	})
	batch(108, "jonas", "Product renders for the landing page", map[string]string{
		"Design/Renders/Halden front – warm grey.jpg":                render(sceneFront, false),
		"Design/Renders/Halden side on slate.jpg":                    render(sceneSide, false),
		"Design/Renders/Halden exploded view.jpg":                    render(sceneExploded, false),
		"Design/Renders/Halden night ride.jpg":                       render(sceneNight, false),
		"Marketing/Photography/Séance photo März 2026/Route map.png": render(sceneMap, true),
		"Marketing/Photography/Séance photo März 2026/Shot list.md":  "# Séance photo, März 2026\n\n| Shot | Where | Time |\n|---|---|---|\n| Bar mount, close | Langstrasse | 17:40 |\n| Beam on wet path | Sihl riverside | 18:30 |\n| Cell swap with gloves | Workshop bench | any |\n",
	})
	site := map[string]string{
		"Website/package.json":       "{\n  \"name\": \"halden-site\",\n  \"private\": true,\n  \"scripts\": { \"dev\": \"vite\", \"build\": \"tsc && vite build\" },\n  \"dependencies\": { \"react\": \"^19.0.0\", \"react-dom\": \"^19.0.0\" }\n}\n",
		"Website/tsconfig.json":      "{ \"compilerOptions\": { \"strict\": true, \"jsx\": \"react-jsx\", \"target\": \"ES2022\", \"module\": \"ESNext\" } }\n",
		"Website/vite.config.ts":     "import { defineConfig } from \"vite\";\n\nexport default defineConfig({ build: { outDir: \"dist\", sourcemap: true } });\n",
		"Website/index.html":         "<!doctype html>\n<meta charset=\"utf-8\">\n<title>Halden — a bike light you can repair</title>\n<link rel=\"stylesheet\" href=\"src/styles/site.css\">\n<div id=\"root\"></div>\n<script type=\"module\" src=\"src/main.tsx\"></script>\n",
		"Website/src/main.tsx":       "import { createRoot } from \"react-dom/client\";\nimport { Home } from \"./pages/Home\";\n\ncreateRoot(document.getElementById(\"root\")!).render(<Home />);\n",
		"Website/src/pages/Home.tsx": homeTSX, "Website/src/pages/Pricing.tsx": pricingTSX,
		"Website/src/components/Hero.tsx": heroTSX, "Website/src/styles/site.css": siteCSS,
		"Website/src/lib/price.ts": "export const euro = (cents: number, locale = \"de-DE\") =>\n  new Intl.NumberFormat(locale, { style: \"currency\", currency: \"EUR\" }).format(cents / 100);\n",
		pricePath:                  pricingFirst,
		"Website/content/faq.md":   faq, "Website/content/repair-promise.md": repairPromise,
		"Website/public/robots.txt":       "User-agent: *\nAllow: /\n",
		"Website/public/site.webmanifest": "{ \"name\": \"Halden\", \"theme_color\": \"#1d2430\", \"display\": \"browser\" }\n",
	}
	batch(96, "tom", "Website, first version", site)
	old := map[string]string{}
	for i := range 34 {
		kind := []string{"hero", "gallery", "press", "spec"}[i%4]
		old[fmt.Sprintf("Website/Archive/2025 landing page/%s-section-%02d.html", kind, i/4+1)] = fmt.Sprintf("<section class=\"%s\">\n  <h2>%s, draft %d</h2>\n  <p>Copy from the pre-order test page, kept for reference.</p>\n</section>\n", kind, strings.ToUpper(kind[:1])+kind[1:], i/4+1)
	}
	batch(90, "cursor", "Keep the old landing page for reference", old)

	suppliers := map[string]string{}
	for _, s := range [][5]string{
		{"Aveiro Moulding", "Aveiro, Portugal", "body and end cap, PA12-GF", "8 weeks", "2.84"},
		{"Lindqvist Optics", "Lund, Sweden", "lens and reflector", "6 weeks", "1.90"},
		{"Kestrel PCB", "Bristol, UK", "LED and USB boards", "4 weeks", "3.10"},
		{"Cellhaus", "Hamburg, Germany", "18650 cells with UN 38.3", "3 weeks", "4.25"},
		{"Nordpack", "Poznań, Poland", "boxes and pulp trays", "5 weeks", "0.72"},
		{"Fixwerk Schrauben", "Winterthur, Switzerland", "Torx T8 screws and O-rings", "2 weeks", "0.11"},
	} {
		dir := "Manufacturing/Suppliers/" + s[0] + "/"
		suppliers[dir+"Profile.md"] = fmt.Sprintf("# %s\n\n**Where:** %s\n**Makes:** %s\n**Lead time:** %s\n**Unit price:** €%s at 2,000\n\n## Notes\n\nPayment 30 %% with the order, 70 %% before shipping. Samples approved by Jonas.\n", s[0], s[1], s[2], s[3], s[4])
		suppliers[dir+"Quotes/Quote "+date(120)+".csv"] = fmt.Sprintf("quantity,unit_eur,tooling_eur,lead\n500,%s,4200,%s\n2000,%s,4200,%s\n5000,%s,3900,%s\n", s[4], s[3], s[4], s[3], s[4], s[3])
		suppliers[dir+"Contact.yaml"] = fmt.Sprintf("company: %s\ncity: %s\nincoterms: DAP Zürich\ncurrency: EUR\nescalate_after_days: 3\n", s[0], s[1])
	}
	batch(84, "jonas", "Supplier profiles and first quotes", suppliers)
	batch(70, "jonas", "Assembly and test plan", map[string]string{
		"Manufacturing/Assembly guide.md": assembly, "Manufacturing/Line stations.yaml": stations,
		"Testing/Test plan.md": testPlan, "Testing/Limits.json": "{\n  \"beam_lux_at_10m_min\": 38,\n  \"standby_current_ua_max\": 12,\n  \"charge_current_ma\": [950, 1050],\n  \"ip_rating\": \"IPX6\",\n  \"drop_height_m\": 1.5\n}\n",
		"Testing/Charts/Battery runtime by build.png": render(sceneChart, true),
	})
	tests := map[string]string{}
	for i, r := range [][3]string{
		{"Drop test", "Pass", "40 drops from 1.5 m onto concrete. Scuffed end cap, no crack."},
		{"Rain chamber", "Pass", "IPX6 for 30 minutes. 0.02 g water inside, at the port flap."},
		{"Cold start", "Pass", "Starts at −20 °C. Runtime falls to 71 %."},
		{"Vibration", "Fail", "Clamp strap walked 4 mm in 2 hours. Added a rubber tooth."},
		{"Vibration retest", "Pass", "No movement after 6 hours."},
		{"Thermal soak", "Pass", "LED board peaked at 78 °C in high mode with no airflow."},
		{"Charge cycles", "Pass", "300 cycles, 92 % of capacity left."},
		{"Salt spray", "Pass", "48 hours. Screw heads dulled, threads clean."},
		{"Dazzle measurement", "Fail", "Glare above the cutoff at 3 m. New reflector ordered."},
		{"Dazzle retest", "Pass", "Under the limit at 3 m and 10 m."},
	} {
		days := 64 - float64(i)*5
		tests[fmt.Sprintf("Testing/Reports/%s %s.md", date(days), r[0])] = fmt.Sprintf("# %s\n\n**Result:** %s\n**Date:** %s\n**Units:** HL-EVT-%02d to HL-EVT-%02d\n\n%s\n", r[0], r[1], date(days), i*3+1, i*3+3, r[2])
	}
	tests["Testing/Logs/burn-in "+date(12)+".log"] = burnLog(t.start.Add(-12 * day))
	batch(58, "tom", "Test reports so far", tests)

	topics := []string{"Tooling slot in Aveiro", "Reflector glare", "Box print proof", "Pre-order page", "Cell shipping rules", "Courier beta", "Firmware auto-off", "Retail margin", "Spare parts shop", "Launch date"}
	for i := range 24 {
		days := float64(172 - i*7)
		if days < 5 {
			break
		}
		a, b := topics[i%len(topics)], topics[(i*3+4)%len(topics)]
		who := []string{"ana", "priya", "tom", "jonas"}[i%4]
		path := fmt.Sprintf("Operations/Meetings/%d/%s Weekly.md", t.start.Add(-d(days)).Year(), date(days))
		t.at(d(days), who, halden, []string{"Weekly notes", "Notes from the weekly", ""}[i%3],
			put(path, fmt.Sprintf("# Weekly, %s\n\nPresent: Ana, Tom, Jonas, Priya.\n\n## %s\n\nWe agreed the next step and who takes it. Open question stays on the list until the sample arrives.\n\n## %s\n\nShort update, no change to the plan.\n\n## Actions\n\n- [x] %s: send the summary\n- [ ] Jonas: confirm dates for %s\n", date(days), a, b, strings.ToUpper(who[:1])+who[1:], strings.ToLower(a))))
	}
	batch(50, "ana", "How we run the company", map[string]string{
		"Operations/Suppliers payment calendar.csv":                                        "due,supplier,eur,status\n2027-01-08,Aveiro Moulding,8400,planned\n2027-01-15,Kestrel PCB,6200,planned\n2027-02-02,Cellhaus,8500,planned\n",
		"Operations/Spare parts policy.md":                                                 "# Spare parts\n\nWe sell every part that can wear out for at least seven years: lens, gasket set, strap, USB-C board, cell door. Price covers cost and posting.\n",
		"Operations/Onboarding checklist.md":                                               "# New person\n\n- [ ] Laptop and drive access\n- [ ] Workshop key\n- [ ] Read the repair promise\n- [ ] Assemble one light from parts\n",
		"Operations/Insurance/Product liability – summary of cover 2027.md":                "# Product liability\n\nCover €5,000,000 per claim, EU and Switzerland. Excludes modified cells. Renews 1 April.\n",
		"Operations/Shipping/Lithium cells – rules for sending spare batteries by post.md": "# Posting spare cells\n\nUN 3481 when packed with the light, UN 3480 alone. Alone means ground only, with the lithium label and a 30 % charge.\n",
	})

	mails := map[string]string{}
	for i, m := range [][2]string{
		{"Welcome", "Your Halden is on its way. Here is how to get the first ride right."},
		{"Mounting", "Put the shim that fits your bar under the strap, then tighten until the light does not twist."},
		{"Charging", "Use any USB-C charger. The dot turns green when the cell is full."},
		{"Repair", "Four screws open the body. We sell every part that can wear out."},
		{"Winter", "Cold shortens runtime. Keep a spare cell in an inside pocket."},
	} {
		mails[onboarding(i+1, m[0])] = fmt.Sprintf("Subject: %s\n\nHi {first_name},\n\n%s\n\nIf anything is unclear, reply to this mail. A person reads every one, usually the same day. We would rather answer ten small questions than have you ride with a loose light.\n\nThere is a short guide with pictures on our site, and a longer one for people who like to open things up.\n\nRide safe,\nPriya and the Halden team\n", m[0], m[1])
	}
	mails["Marketing/Email/Sequence.yaml"] = "sequence: onboarding\nfrom: priya@halden.bike\nsteps:\n  - { day: 0, file: 01 Welcome.md }\n  - { day: 2, file: 02 Mounting.md }\n  - { day: 5, file: 03 Charging.md }\n  - { day: 14, file: 04 Repair.md }\n  - { day: 40, file: 05 Winter.md }\n"
	mails["Marketing/Press/Press release draft.md"] = pressRelease
	mails["Marketing/Press/Journalists.csv"] = "name,outlet,language,note\nL. Meier,Velojournal,de,likes repair stories\nC. Dubois,Weelz,fr,asks for weight\nJ. de Vries,Fietsmagazine,nl,wants a sample\nA. Kowalska,Rowerowy Blog,pl,covers commuting\n"
	mails["Marketing/Social/Posts for January.csv"] = "date,channel,text\n2027-01-05,mastodon,Four screws. That is the whole trick.\n2027-01-12,instagram,What is inside a Halden\n2027-01-19,mastodon,Why we print the part numbers on the parts\n2027-01-26,instagram,Cold test at minus twenty\n"
	batch(34, "priya", "Onboarding emails and press list", mails)

	for i, s := range []string{"Strap too short for a cargo bike bar", "Light switches off at traffic lights", "Where do I buy a second cell", "Beam points too high", "Port flap came loose", "Invoice needs a VAT number", "Ships to Norway?", "Charging dot stays orange", "Lost a screw", "Can it run while charging", "Mount for a saddle post", "Scratch on arrival", "Firmware update on Windows", "Gift card", "Runtime in the cold", "Dynamo charging question"} {
		days := 30 - float64(i)*1.7
		path := fmt.Sprintf("Support/Tickets/HL-%d %s.md", 1041+i, s)
		who := []string{"priya", "priya", "claude", "tom"}[i%4]
		t.at(d(days), who, halden, "Log ticket HL-"+fmt.Sprint(1041+i), put(path, fmt.Sprintf("# HL-%d: %s\n\nOpened %s. Pilot rider.\n\n**Question:** %s.\n\n**Answer:** Sent the steps and, where a part was needed, posted it the same week.\n\n**Status:** closed\n", 1041+i, s, date(days), s)))
	}
	batch(28, "priya", "Support macros and returns log", map[string]string{
		"Support/Macros.md":       "# Replies we use often\n\n## Where is my order\n\nYour order left our bench on {date}. Tracking: {link}.\n\n## A part broke\n\nSorry about that. Tell us which part, or send a photo, and we post a new one. No need to send the light back.\n",
		"Support/Returns log.csv": returnsLog,
	})
	batch(21, "tom", "Orders from the pre-order test", map[string]string{"Operations/Orders/Orders 2026.csv": orders(t.start)})
	batch(17, "jonas", "Sound for the low battery warning, and the line export", map[string]string{
		"Firmware/assets/low-battery-beep.wav":                        wave(),
		"Manufacturing/Line exports/pilot-run-labels.zip":             zipOf("HL-0001.zpl", "HL-0002.zpl", "HL-0003.zpl", "README.txt"),
		"Manufacturing/Line exports/Datasheet Halden 400 (print).pdf": textPDF("Halden 400 data sheet", datasheetPages),
	})
	t.at(d(16), "ana", halden, "One-pager for the retail meetings", put("Halden one-pager.pdf", textPDF("Halden", onePager)))
	batch(15, "ana", "Budget for next year", map[string]string{"Budget 2027.csv": budget})

	// The launch plan and the pricing page have a history worth reading.
	for _, v := range []struct {
		ago          float64
		who, message string
		pairs        []string
	}{
		{130, "tom", "Firmware dates", []string{"- [ ] Firmware feature complete", "- [ ] Firmware feature complete by 15 January"}},
		{88, "priya", "Add the marketing track", []string{"## Risks", "## Marketing\n\n- Press samples to six journalists in February\n- Onboarding emails ready before the first parcel\n\n## Risks"}},
		{61, "claude", "Tidy the risk table", []string{"| Cell supply | Cellhaus holds 3,000 for us | Jonas |", "| Cell supply | Cellhaus holds 3,000 cells until March | Jonas |"}},
		{33, "ana", "Move the launch to 9 March", []string{"**Launch:** 2 March 2027", "**Launch:** 9 March 2027"}},
		{12, "priya", "Six shops said yes", []string{"Four bike shops", "Six bike shops"}},
		{4, "tom", "Release candidate is out", []string{"- [ ] Firmware feature complete by 15 January", "- [x] Firmware feature complete (1.0.0-rc1)"}},
	} {
		t.at(d(v.ago), v.who, halden, v.message, edit(launchPath, v.pairs...))
	}
	t.at(d(45), "priya", halden, "Say what is in the box", edit(pricePath, "Includes the light.", "Includes the light, one cell, a strap and three shims."))
	t.at(d(9), "ana", halden, "Retail price is €89", edit(pricePath, "**€85**", "**€89**"))
	t.at(d(3), "priya", halden, "Add the spare cell", edit(pricePath, "| Strap and shim set | €7 |", "| Strap and shim set | €7 |\n| Spare cell 18650 | €12 |"))
	t.at(d(10), "jonas", halden, "Kestrel changed the LED board price", edit("Hardware/BOM/Parts list.csv", "HL-PCB-LED,LED board,Kestrel PCB,1,3.10", "HL-PCB-LED,LED board,Kestrel PCB,1,2.95"))
	t.at(d(5), "cursor", halden, "Longer strap for cargo bars", edit("Hardware/BOM/Parts list.csv", "Strap 220 mm", "Strap 260 mm", "HL-SCR-T8,", "HL-SCR-T8X,"))
	t.at(d(8), "codex", halden, "Skip empty lines in the burn-in log", edit("Tools/burn_in_report.py", "    for line in path.read_text().splitlines():\n", "    for line in path.read_text().splitlines():\n        if not line.strip():\n            continue\n"))

	// Deleted files, a folder among them.
	batch(14, "tom", "Scratch notes", map[string]string{
		"Design/Old concepts/Concept A – clip-on.md":   "# Concept A\n\nClip-on body. Dropped: the clip was the first thing to break.\n",
		"Design/Old concepts/Concept B – glued.md":     "# Concept B\n\nGlued body. Dropped: nobody can open it.\n",
		"Design/Old concepts/Concept C – two cells.md": "# Concept C\n\nTwo cells. Dropped: too heavy.\n",
		"Operations/Old price sheet.csv":               "sku,eur\nHL-400,79\n",
		"Marketing/Press/Embargo note (old).md":        "Embargo until further notice.\n",
		"Tools/test_serial.py":                         "import serial.tools.list_ports\nprint([p.device for p in serial.tools.list_ports.comports()])\n",
		"Website/src/components/Banner.tsx":            "export const Banner = () => <p>Pre-orders open soon.</p>;\n",
		"Firmware/releases/notes 0.8.txt":              "0.8: first boards. Do not ship.\n",
		"Testing/Reports/Rain chamber draft.md":        "# Rain chamber\n\nWaiting for numbers.\n",
		"Manufacturing/Line stations (old).yaml":       "stations: 3\n",
		"Support/Macros backup.md":                     "# Old replies\n",
	})
	t.at(d(13), "ana", halden, "Drop the old concepts", del("Design/Old concepts"))
	t.at(d(11), "priya", halden, "Old price sheet", del("Operations/Old price sheet.csv"), del("Marketing/Press/Embargo note (old).md"))
	t.at(d(6), "tom", halden, "Clean up", del("Tools/test_serial.py"), del("Website/src/components/Banner.tsx"), del("Firmware/releases/notes 0.8.txt"))
	t.at(d(2.2), "jonas", halden, "", del("Testing/Reports/Rain chamber draft.md"), del("Manufacturing/Line stations (old).yaml"), del("Support/Macros backup.md"))

	// A report written from two files, one of which changed afterwards.
	t.after(d(2), func() {
		t.commit("claude", halden, "Summarise the pilot returns", []string{"Support/Returns log.csv", "Testing/Test plan.md"}, put(reportPath, returnsReport))
	})
	t.at(20*time.Hour, "priya", halden, "Two more returns came in", edit("Support/Returns log.csv", "HL-0093,2026-12,strap,replaced\n", "HL-0093,2026-12,strap,replaced\nHL-0117,2026-12,port flap,replaced\nHL-0121,2026-12,lens scratch,replaced\n"))
}

// office fills the two other drives.
func (t *team) office(finance, clients string) {
	f := func(days int, who, message string, files ...[2]string) {
		var changes []change
		for _, x := range files {
			changes = append(changes, put(x[0], x[1]))
		}
		t.at(time.Duration(days)*day, who, finance, message, changes...)
	}
	f(150, "ana", "Start the books", [2]string{"README.md", "# Finance\n\nBooks, payroll and the forecast. Ana and Priya only; Mei can read.\n"},
		[2]string{"Chart of accounts.csv", "code,name\n1000,Bank\n3000,Sales\n4000,Cost of goods\n5000,Salaries\n6000,Rent\n"})
	var statements [][2]string
	for i, m := range []string{"07 July", "08 August", "09 September", "10 October", "11 November"} {
		statements = append(statements, [2]string{"Statements/2026/" + m + ".csv", fmt.Sprintf("date,text,eur\n2026-%s-01,Workshop rent,-1450\n2026-%s-12,Pre-order payments,%d\n2026-%s-25,Salaries,-28600\n", m[:2], m[:2], 2400+i*1830, m[:2])})
	}
	f(24, "priya", "Statements to November", statements...)
	f(20, "ana", "Forecast for the board", [2]string{"Forecast 2027.csv", "month,units,revenue_eur,cash_eur\n2027-01,0,0,212000\n2027-02,0,0,168000\n2027-03,600,53400,151000\n2027-04,450,40050,149500\n2027-05,500,44500,156000\n2027-06,620,55180,171000\n"},
		[2]string{"Grants/Innosuisse application – summary.md", "# Innosuisse\n\nAsked for CHF 60,000 toward the repair test rig. Decision expected in February.\n"},
		[2]string{"Grants/Deadlines.md", "# Deadlines\n\n- [ ] 31 January: interim report\n- [ ] 15 March: cost statement\n"})
	f(9, "priya", "Invoices for tooling", [2]string{"Invoices/2026-11 Aveiro Moulding tooling.pdf", textPDF("Invoice AM-2231", [][]string{{"Aveiro Moulding", "Tooling for body and end cap", "Total EUR 8,400.00", "Due 8 January 2027"}})},
		[2]string{"Invoices/2026-12 Kestrel PCB.pdf", textPDF("Invoice KP-0907", [][]string{{"Kestrel PCB Ltd", "2,000 LED boards, deposit", "Total EUR 1,770.00"}})},
		[2]string{"Payroll/Salaries 2027.yaml", "currency: CHF\nreview_month: 4\nbands:\n  engineer: [92000, 108000]\n  operations: [78000, 92000]\n"})
	t.at(3*day, "ana", finance, "Raise the March units", edit("Forecast 2027.csv", "2027-03,600,53400", "2027-03,700,62300"))

	accounts := [][4]string{
		{"Radhaus Zürich", "Zürich", "Frau Keller", "40"}, {"Cycles Lévêque", "Lyon", "M. Lévêque", "25"},
		{"Fietsen de Vries", "Utrecht", "Sanne de Vries", "60"}, {"Pedal & Chain", "Bristol", "Owen Hart", "20"},
		{"Ciclo Sá", "Porto", "João Sá", "15"}, {"Rowery Żoliborz", "Warsaw", "Marta Zając", "30"},
	}
	for i, a := range accounts {
		t.at(time.Duration(40-i*5)*day, []string{"priya", "tom"}[i%2], clients, "Add "+a[0], put(a[0]+"/Account.md",
			fmt.Sprintf("# %s\n\n**Town:** %s\n**Contact:** %s\n**First order:** %s units\n\n## History\n\nMet at the trade fair. They want spare straps and lenses on the counter, not only online.\n", a[0], a[1], a[2], a[3])))
		if i < 4 {
			t.at(time.Duration(8-i)*day, "priya", clients, "", put(a[0]+"/Order "+fmt.Sprint(2027000+i)+".csv", fmt.Sprintf("sku,qty,eur\nHL-400,%s,52.00\nHL-STRAP,10,3.50\nHL-LENS,5,2.90\n", a[3])))
		}
	}
	t.at(30*day, "priya", clients, "Retail terms", put("Retail terms.md", "# Retail terms\n\n- 35 % margin from 10 units\n- Spare parts at cost plus 10 %\n- Payment 30 days after delivery\n- Returns: we send the part, the shop keeps the light\n"),
		put("Pipeline.csv", "shop,stage,next\nRadhaus Zürich,ordered,deliver in March\nCycles Lévêque,ordered,send display\nVelo Åkesson,talking,call in January\n"))
}

// recent is the last day: what the console shows first, and what waits for a person.
func (t *team) recent(halden string) {
	ctx := context.Background()
	const m, h = time.Minute, time.Hour
	t.at(22*h, "tom", halden, "Log the night's burn-in", put("Testing/Logs/burn-in "+t.start.Add(-day).Format(time.DateOnly)+".log", burnLog(t.start.Add(-day))))
	// Codex edits the launch plan offline while Ana changes the same line.
	t.after(19*h, func() {
		codex := t.writer(t.secrets["codex"], halden)
		text := check(readAll(codex.drive, launchPath))
		late := codex.put(launchPath, strings.Replace(text, "- [ ] Order 2,000 cells", "- [ ] Order 2,400 cells, with spares", 1))
		late.OnConflict = api.Copy
		t.clock.set(t.start.Add(-19*h - 8*m))
		t.commit("ana", halden, "Order date for the cells", nil, edit(launchPath, "- [ ] Order 2,000 cells", "- [ ] Order 2,000 cells by 8 January"))
		t.clock.set(t.start.Add(-19 * h))
		result := check(codex.drive.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Session: sessions["codex"], Message: "Sync offline edit", Ops: []api.Op{late}}))
		if result.Results[0].Outcome != api.Copied {
			panic("the late edit of the launch plan was not copied")
		}
	})
	t.at(15*h, "jonas", halden, "Second source for the strap", edit("Hardware/BOM/Second source candidates.csv", "strap,Webbing Co,quoted", "strap,Webbing Co,samples ordered"))
	t.at(11*h, "codex", halden, "Draft release notes for 1.0", put("Firmware/releases/Release notes 1.0.md", releaseNotes))
	t.at(9*h, "priya", halden, "Two questions from shops", edit("Website/content/faq.md", "## Is it waterproof?", "## Can a shop repair it?\n\nYes. Any shop with a T8 driver can, and we post parts to shops free.\n\n## Is it waterproof?"))
	t.at(7*h, "cursor", halden, "Show the price per part", edit("Website/src/pages/Pricing.tsx", "<h1>Pricing</h1>", "<h1>Pricing</h1>\n      <p className=\"lede\">Every part has its own price.</p>"))
	t.at(5*h, "claude", halden, "Weekly summary for Monday", put("Operations/Meetings/Summary for Monday.md", mondaySummary))
	// Cursor asks to delete the old landing page. Too much to do without a person.
	t.after(3*h, func() {
		w := t.writer(t.secrets["cursor"], halden)
		_, err := w.drive.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Session: sessions["cursor"], Message: "Remove the 2025 landing page, nothing links to it",
			Ops: []api.Op{w.remove("Website/Archive/2025 landing page")}})
		if api.CodeOf(err) != api.CodeHeld {
			panic(fmt.Sprintf("the large delete was not held: %v", err))
		}
	})
	t.at(2*h, "jonas", halden, "", edit("Manufacturing/Assembly guide.md", "Torque 0.4 Nm.", "Torque 0.4 Nm. Do not use a powered driver."))
	// Claude proposes shorter emails in a draft of its own.
	t.after(95*m, func() {
		claude := check(t.srv.Account(t.secrets["claude"]))
		made := check(claude.(api.Drafts).CreateDraft(ctx, halden, api.DraftRequest{Name: draftName}))
		short := func(n int, title, body string) change {
			return put(onboarding(n, title), "Subject: "+title+"\n\nHi {first_name},\n\n"+body+"\n\nReply if anything is unclear.\n\nPriya\n")
		}
		t.commit("claude", made.ID, "Cut the first three to a few lines", nil,
			short(1, "Welcome", "Your Halden is on its way. Fit the shim, pull the strap tight, and ride."),
			short(2, "Mounting", "Pick the shim for your bar. Tighten until the light does not twist."),
			short(3, "Charging", "Any USB-C charger works. Green dot means full."))
		t.clock.set(t.start.Add(-92 * m))
		t.commit("claude", made.ID, "Fold winter tips into one short mail about care", nil,
			put("Marketing/Email/Onboarding/06 Care.md", "Subject: Looking after it\n\nHi {first_name},\n\nWipe the lens, close the flap, and in winter carry a spare cell inside your coat.\n\nPriya\n"),
			del(onboarding(5, "Winter")))
	})
	t.at(41*m, "codex", halden, "Count failures by station", edit("Tools/burn_in_report.py", "def main() -> None:", "def by_station(rows: list[dict]) -> Counter:\n    return Counter(r[\"station\"] for r in rows if r[\"result\"] != \"ok\")\n\n\ndef main() -> None:", "    print(f\"{len(failed)} of {len(rows)} boards failed\")", "    print(f\"{len(failed)} of {len(rows)} boards failed\")\n    for station, count in by_station(rows).most_common():\n        print(f\"  station {station}: {count}\")"))
	t.at(14*m, "priya", halden, "Press samples go out 16 February", edit(launchPath, "- Press samples to six journalists in February", "- Press samples to six journalists on 16 February"))
	t.at(6*m, "tom", halden, "Turn off after three minutes, not five", edit("Firmware/internal/beam/modes.go", "const AutoOff = 5 * time.Minute", "const AutoOff = 3 * time.Minute"))
	t.at(2*m, "claude", halden, "Pricing page: pre-order price and repair promise", edit(pricePath,
		"One light, one price.", "One light, one price, and every part on its own.",
		"**€89**", "**€89** — pre-order **€79** until 28 February",
		"Includes the light, one cell, a strap and three shims.", "Includes the light, one cell, a strap, three shims and a T8 key.",
		"| Spare cell 18650 | €12 |", "| Spare cell 18650 | €12 |\n| USB-C board | €6 |",
		"Ships in March.", "Ships from 9 March 2027.",
		"Two year warranty.", "Two year warranty, and spare parts for seven years."))
}

// busy keeps two agents adding to three files, one save for each call.
func (t *team) busy(halden string) func(int) {
	agents := []string{"claude", "codex"}
	files := []struct {
		path, title string
		lines       []string
	}{
		{"Testing/Bench notes.md", "# Bench notes", []string{"Board current within limits.", "Charge current 1.01 A, in range.", "Beam at 10 m: 41 lux.", "Standby draw 9 µA."}},
		{"Support/Ideas from riders.md", "# Ideas from riders", []string{"A rider asked for a helmet mount.", "A shop asked for a counter display.", "Someone wants a longer USB cable in the box.", "Request for a matte black end cap."}},
		{"Operations/Launch checklist.md", "# Launch checklist", []string{"- [ ] Check shipping labels", "- [ ] Proofread the box copy", "- [ ] Test the order mail", "- [ ] Count spare straps"}},
	}
	return func(i int) {
		// Codex tests while Claude goes between the other two.
		who, f := agents[i%len(agents)], files[0]
		if who == "claude" {
			f = files[1+i/2%2]
		}
		w := t.writer(t.secrets[who], halden)
		text, err := readAll(w.drive, f.path)
		if api.CodeOf(err) == api.CodeNotFound {
			text = f.title + "\n\n"
		} else {
			must(err)
		}
		op := w.put(f.path, text+f.lines[i/len(files)%len(f.lines)]+"\n")
		op.OnConflict = api.Merge
		check(w.drive.Commit(context.Background(), api.CommitRequest{Key: api.NewKey(), Session: sessions[who], Ops: []api.Op{op}}))
	}
}

// keepBusy calls save now and then until the returned function is called, which
// waits for the last save to end.
func keepBusy(ctx context.Context, save func(int), every time.Duration) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			func() {
				defer func() {
					if p := recover(); p != nil {
						log.Printf("busy: %v", p)
					}
				}()
				save(i)
			}()
		}
	}()
	return func() { cancel(); <-done }
}

func onboarding(n int, title string) string {
	return fmt.Sprintf("Marketing/Email/Onboarding/%02d %s.md", n, title)
}

func orders(now time.Time) string {
	var b strings.Builder
	b.WriteString("order,date,country,qty,total_eur,status\n")
	r := rand.New(rand.NewPCG(1, 2))
	countries := []string{"CH", "DE", "FR", "NL", "GB", "PL", "PT", "AT", "DK"}
	for i := range 460 {
		qty := 1 + r.IntN(100)/75 + r.IntN(100)/90
		status := "paid"
		if i%37 == 0 {
			status = "refunded"
		} else if i > 430 {
			status = "pending"
		}
		fmt.Fprintf(&b, "HL-%05d,%s,%s,%d,%.2f,%s\n", 10001+i, now.Add(-time.Duration(460-i)*4*time.Hour-22*day).Format(time.DateOnly), countries[r.IntN(len(countries))], qty, float64(qty)*79, status)
	}
	return b.String()
}

func partsList() string {
	var b strings.Builder
	b.WriteString("sku,name,supplier,qty,unit_eur,material\n")
	for _, p := range []string{
		"HL-BODY,Body,Aveiro Moulding,1,2.84,PA12-GF30", "HL-CAP,End cap,Aveiro Moulding,1,0.62,PA12-GF30", "HL-DOOR,Cell door,Aveiro Moulding,1,0.41,PA12",
		"HL-LENS,Lens,Lindqvist Optics,1,1.90,PMMA", "HL-REFL,Reflector,Lindqvist Optics,1,0.85,PC", "HL-RING,Lens ring,Aveiro Moulding,1,0.33,aluminium",
		"HL-PCB-LED,LED board,Kestrel PCB,1,3.10,MCPCB", "HL-PCB-USB,USB-C board,Kestrel PCB,1,1.15,FR4", "HL-LED,LED XP-L2,Kestrel PCB,1,1.40,",
		"HL-CELL,Cell 18650 3350 mAh,Cellhaus,1,4.25,", "HL-SPR,Cell spring,Fixwerk Schrauben,2,0.06,steel", "HL-SCR-T8,Screw M2.5x8 T8,Fixwerk Schrauben,4,0.03,A2 steel",
		"HL-ORING,O-ring 38x1.5,Fixwerk Schrauben,2,0.09,NBR", "HL-GASK,Port flap gasket,Aveiro Moulding,1,0.18,TPE", "HL-STRAP,Strap 220 mm,Aveiro Moulding,1,0.74,TPU",
		"HL-SHIM22,Shim 22.2 mm,Aveiro Moulding,1,0.12,TPU", "HL-SHIM25,Shim 25.4 mm,Aveiro Moulding,1,0.12,TPU", "HL-SHIM31,Shim 31.8 mm,Aveiro Moulding,1,0.14,TPU",
		"HL-KEY,T8 key,Fixwerk Schrauben,1,0.22,steel", "HL-BOX,Box,Nordpack,1,0.52,board", "HL-TRAY,Pulp tray,Nordpack,1,0.20,pulp", "HL-LEAF,Repair leaflet,Nordpack,1,0.05,paper",
	} {
		b.WriteString(p + "\n")
	}
	return b.String()
}

func dischargeCurve() string {
	var b strings.Builder
	b.WriteString("percent,volts\n")
	for p := 100; p >= 0; p -= 5 {
		x := float64(p) / 100
		fmt.Fprintf(&b, "%d,%.3f\n", p, 3.0+0.75*math.Pow(x, 0.35)+0.45*x*x*x)
	}
	return b.String()
}

func burnLog(start time.Time) string {
	var b strings.Builder
	for i := range 320 {
		result, level := "ok", "INFO "
		if i%97 == 41 {
			result, level = "charge_current_low", "WARN "
		}
		fmt.Fprintf(&b, "%s %sboard=HL-%04d station=%d current_ma=%d temp_c=%.1f result=%s\n", start.Add(time.Duration(i)*90*time.Second).Format(time.RFC3339), level, 200+i, i%4+1, 985+(i*13)%40, 41+float64(i%23)/3, result)
	}
	return b.String()
}

func stepFile(name string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ISO-10303-21;\nHEADER;\nFILE_NAME('%s');\nENDSEC;\nDATA;\n", name)
	for i := range 600 {
		fmt.Fprintf(&b, "#%d=CARTESIAN_POINT('',(%.3f,%.3f,%.3f));\n", i+1, 19*math.Cos(float64(i)/9), 19*math.Sin(float64(i)/9), float64(i)/8)
	}
	return b.String() + "ENDSEC;\nEND-ISO-10303-21;\n"
}

func zipOf(names ...string) string {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range names {
		f := check(z.Create(name))
		check(fmt.Fprintf(f, "^XA^FO40,40^FD%s^FS^XZ\n", name))
	}
	must(z.Close())
	return b.String()
}

func textPDF(title string, pages [][]string) string {
	escape := strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`)
	objects := []string{"<< /Type /Catalog /Pages 2 0 R >>", "", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>"}
	var kids []string
	for n, lines := range pages {
		var text strings.Builder
		text.WriteString("BT /F1 22 Tf 72 740 Td (")
		if n == 0 {
			text.WriteString(escape.Replace(title))
		}
		text.WriteString(") Tj /F1 11 Tf")
		for _, line := range lines {
			fmt.Fprintf(&text, " 0 -20 Td (%s) Tj", escape.Replace(line))
		}
		text.WriteString(" ET")
		page := len(objects) + 1
		kids = append(kids, fmt.Sprintf("%d 0 R", page))
		objects = append(objects,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 3 0 R >> >> >>", page+1),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", text.Len(), text.String()))
	}
	objects[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(kids))
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	var offsets []int
	for i, object := range objects {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return b.String()
}

func blocks(title string, names ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 640 %d\" font-family=\"Helvetica, sans-serif\">\n  <rect width=\"100%%\" height=\"100%%\" fill=\"#f4f1ea\"/>\n  <text x=\"32\" y=\"44\" font-size=\"22\" fill=\"#1d2430\">%s</text>\n", 90+len(names)*62, title)
	for i, name := range names {
		y := 70 + i*62
		fmt.Fprintf(&b, "  <rect x=\"%d\" y=\"%d\" width=\"280\" height=\"44\" rx=\"8\" fill=\"#fff\" stroke=\"#1d2430\"/>\n  <text x=\"%d\" y=\"%d\" font-size=\"16\" fill=\"#1d2430\">%s</text>\n", 40+i%2*120, y, 56+i%2*120, y+28, name)
		if i < len(names)-1 {
			fmt.Fprintf(&b, "  <path d=\"M%d %d v18\" stroke=\"#e2622b\" stroke-width=\"3\"/>\n", 240, y+44)
		}
	}
	return b.String() + "</svg>\n"
}

func wordmark(ink, ground string) string {
	return fmt.Sprintf("<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 420 120\">\n  <rect width=\"420\" height=\"120\" fill=\"%s\"/>\n  <circle cx=\"62\" cy=\"60\" r=\"26\" fill=\"#e2622b\"/>\n  <path d=\"M74 48 L120 34 V86 L74 72Z\" fill=\"#e2622b\" opacity=\"0.35\"/>\n  <text x=\"140\" y=\"76\" font-family=\"Helvetica, sans-serif\" font-size=\"48\" font-weight=\"600\" fill=\"%s\">halden</text>\n</svg>\n", ground, ink)
}

// Pictures are drawn from a few soft shapes.

type rgb [3]float64

const width, height = 1600, 1067

type canvas []rgb

func (c canvas) ground(top, bottom rgb, floor float64) {
	for y := range height {
		t := float64(y) / height
		col := mix(top, bottom, t)
		if t > floor {
			col = mix(col, rgb{0, 0, 0}, 0.10*(1-math.Min(1, (t-floor)*4)))
		}
		for x := range width {
			dx, dy := float64(x)/width-0.35, t-0.25
			c[y*width+x] = mix(col, rgb{255, 250, 240}, 0.18*math.Max(0, 1-2*math.Hypot(dx, dy)))
		}
	}
}

func mix(a, b rgb, t float64) rgb {
	return rgb{a[0] + (b[0]-a[0])*t, a[1] + (b[1]-a[1])*t, a[2] + (b[2]-a[2])*t}
}

// box draws a rounded rectangle. soft is the width of its edge; shade lights
// it from above like a cylinder lying on its side.
func (c canvas) box(x, y, w, h, r, soft float64, col rgb, alpha, shade float64) {
	for py := max(0, int(y-soft)); py < min(height, int(y+h+soft)+1); py++ {
		for px := max(0, int(x-soft)); px < min(width, int(x+w+soft)+1); px++ {
			dx := math.Max(math.Max(x+r-float64(px), float64(px)-(x+w-r)), 0)
			dy := math.Max(math.Max(y+r-float64(py), float64(py)-(y+h-r)), 0)
			a := alpha * math.Min(1, math.Max(0, 0.5+(r-math.Hypot(dx, dy))/soft))
			if a == 0 {
				continue
			}
			paint := col
			if shade != 0 {
				v := (float64(py) - y) / h
				light := math.Exp(-math.Pow((v-0.25)*5, 2))*0.45 - math.Max(0, v-0.45)*0.9
				if light > 0 {
					paint = mix(col, rgb{255, 255, 255}, light*shade)
				} else {
					paint = mix(col, rgb{0, 0, 0}, -light*shade)
				}
			}
			c[py*width+px] = mix(c[py*width+px], paint, a)
		}
	}
}

func (c canvas) disc(x, y, r, soft float64, col rgb, alpha float64) {
	c.box(x-r, y-r, 2*r, 2*r, r, soft, col, alpha, 0)
}

// lamp draws the light from the side, its lens to the right.
func (c canvas) lamp(x, y, s float64, body rgb) {
	c.box(x-20*s, y+250*s, 700*s, 50*s, 25*s, 90*s, rgb{0, 0, 0}, 0.35, 0)
	c.box(x+200*s, y+170*s, 120*s, 110*s, 30*s, 1.5, rgb{38, 40, 44}, 1, 0.6)
	c.box(x, y, 540*s, 200*s, 80*s, 1.5, body, 1, 0.85)
	c.box(x+500*s, y-14*s, 80*s, 228*s, 30*s, 1.5, rgb{190, 192, 196}, 1, 0.9)
	c.box(x+562*s, y+12*s, 44*s, 176*s, 22*s, 2, rgb{225, 238, 248}, 1, 0.4)
	c.box(x+70*s, y-16*s, 90*s, 30*s, 14*s, 1.5, rgb{226, 98, 43}, 1, 0.5)
	for i := range 4 {
		c.disc(x+(60+float64(i)*120)*s, y+168*s, 9*s, 1.5, rgb{20, 22, 26}, 0.8)
	}
}

type scene int

const (
	sceneFront scene = iota
	sceneSide
	sceneExploded
	sceneNight
	sceneMap
	sceneChart
)

func colourStudy() string {
	c := make(canvas, width*height)
	c.ground(rgb{244, 241, 234}, rgb{232, 228, 219}, 2)
	for i, col := range []rgb{{29, 36, 48}, {226, 98, 43}, {244, 193, 92}, {112, 138, 122}, {90, 116, 148}, {201, 196, 185}} {
		x := 110 + float64(i%3)*480
		y := 110 + float64(i/3)*450
		c.box(x+14, y+22, 420, 390, 26, 40, rgb{0, 0, 0}, 0.18, 0)
		c.box(x, y, 420, 390, 26, 1.5, col, 1, 0)
		c.box(x, y+290, 420, 100, 0, 1.5, rgb{255, 255, 255}, 0.85, 0)
		c.box(x+28, y+318, 190, 14, 7, 1.5, rgb{29, 36, 48}, 0.8, 0)
		c.box(x+28, y+350, 110, 10, 5, 1.5, rgb{29, 36, 48}, 0.35, 0)
	}
	return c.encode(true)
}

func render(s scene, asPNG bool) string {
	c := make(canvas, width*height)
	ink := rgb{40, 46, 58}
	switch s {
	case sceneFront:
		c.ground(rgb{214, 207, 196}, rgb{176, 168, 156}, 0.68)
		c.box(540, 760, 520, 60, 30, 110, rgb{0, 0, 0}, 0.4, 0)
		c.disc(800, 500, 300, 2, ink, 1)
		c.disc(800, 500, 250, 2, rgb{188, 191, 196}, 1)
		c.disc(800, 500, 205, 3, rgb{30, 34, 40}, 1)
		c.disc(800, 500, 180, 140, rgb{150, 180, 205}, 0.9)
		c.disc(800, 500, 62, 20, rgb{255, 214, 120}, 1)
		c.disc(722, 420, 70, 90, rgb{255, 255, 255}, 0.7)
		c.box(730, 178, 140, 46, 20, 1.5, rgb{226, 98, 43}, 1, 0.5)
	case sceneSide:
		c.ground(rgb{74, 84, 100}, rgb{38, 44, 56}, 0.66)
		c.lamp(360, 390, 1.5, rgb{44, 49, 60})
	case sceneExploded:
		c.ground(rgb{246, 243, 236}, rgb{219, 213, 202}, 0.75)
		c.box(160, 760, 1280, 50, 25, 100, rgb{0, 0, 0}, 0.25, 0)
		c.box(150, 420, 90, 230, 36, 1.5, ink, 1, 0.8)
		c.box(300, 470, 400, 130, 60, 1.5, rgb{112, 138, 122}, 1, 0.9)
		c.box(700, 505, 34, 60, 8, 1.5, rgb{185, 185, 190}, 1, 0.6)
		c.box(790, 430, 40, 210, 8, 1.5, rgb{40, 110, 80}, 1, 0.3)
		c.disc(810, 535, 24, 2, rgb{250, 205, 90}, 1)
		c.box(900, 420, 260, 230, 90, 1.5, ink, 1, 0.8)
		c.box(1220, 410, 70, 250, 26, 1.5, rgb{192, 194, 198}, 1, 0.9)
		c.box(1350, 440, 40, 190, 20, 2, rgb{190, 220, 240}, 0.85, 0.5)
		for i := range 4 {
			x := 340 + float64(i)*90
			c.box(x, 300, 26, 16, 6, 1.5, ink, 1, 0.5)
			c.box(x+8, 316, 10, 60, 4, 1.5, rgb{150, 152, 158}, 1, 0.5)
		}
	case sceneNight:
		c.ground(rgb{8, 14, 30}, rgb{30, 34, 46}, 0.62)
		for i := range 70 {
			c.disc(float64((i*617)%1600), float64((i*241)%430), 1.5+float64(i%3), 2, rgb{220, 230, 255}, 0.7)
		}
		for i := range 60 {
			t := float64(i) / 60
			c.box(640+t*900, 520-t*40, 120, 90+t*360, 40, 90, rgb{255, 226, 160}, 0.055*(1-t), 0)
		}
		c.box(0, 850, 1600, 220, 0, 3, rgb{18, 20, 28}, 0.9, 0)
		for i := range 9 {
			c.box(float64(i)*200+40, 950, 100, 10, 5, 2, rgb{230, 200, 120}, 0.6, 0)
		}
		c.lamp(230, 470, 0.7, rgb{60, 66, 78})
		c.disc(660, 540, 90, 140, rgb{255, 240, 205}, 0.95)
	case sceneMap:
		c.ground(rgb{238, 234, 224}, rgb{232, 227, 216}, 2)
		for i := range 12 {
			c.box(float64(i)*140+30, 0, 14, height, 0, 2, rgb{255, 255, 255}, 1, 0)
		}
		for i := range 8 {
			c.box(0, float64(i)*145+40, width, 12, 0, 2, rgb{255, 255, 255}, 1, 0)
		}
		for i := range 500 {
			t := float64(i) / 500
			c.disc(t*1800-80, 760-t*420+90*math.Sin(t*5), 52, 3, rgb{158, 190, 208}, 1)
		}
		c.box(1050, 90, 370, 260, 80, 4, rgb{183, 205, 166}, 1, 0)
		for i := range 600 {
			t := float64(i) / 600
			c.disc(180+t*1200, 900-t*700+130*math.Sin(t*7), 8, 2, rgb{226, 98, 43}, 1)
		}
		c.disc(180, 900, 26, 2, ink, 1)
		c.disc(1380, 285, 26, 2, ink, 1)
	case sceneChart:
		c.ground(rgb{252, 251, 248}, rgb{246, 244, 238}, 2)
		for i := range 5 {
			c.box(120, 150+float64(i)*180, 1360, 2, 0, 1, rgb{200, 196, 188}, 1, 0)
		}
		for i, v := range []float64{0.34, 0.41, 0.52, 0.49, 0.63, 0.7, 0.68, 0.86} {
			x := 180 + float64(i)*165
			c.box(x, 870-720*v, 100, 720*v, 10, 1.5, mix(rgb{90, 116, 148}, rgb{226, 98, 43}, float64(i)/7), 1, 0)
		}
		c.box(120, 100, 420, 22, 11, 1.5, ink, 1, 0)
	}
	return c.encode(asPNG)
}

func (c canvas) encode(asPNG bool) string {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for i, p := range c {
		x, y := i%width, i/width
		// A little grain keeps gradients from banding.
		n := float64((x*7919+y*104729)%5) - 2
		if asPNG {
			n = 0
		}
		clamp := func(v float64) uint8 { return uint8(math.Max(0, math.Min(255, v+n))) }
		img.SetRGBA(x, y, color.RGBA{clamp(p[0]), clamp(p[1]), clamp(p[2]), 255})
	}
	var b bytes.Buffer
	if asPNG {
		must(png.Encode(&b, img))
	} else {
		must(jpeg.Encode(&b, img, &jpeg.Options{Quality: 80}))
	}
	return b.String()
}
