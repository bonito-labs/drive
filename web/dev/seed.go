package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/server"
)

// started is what the dev server prints.
type started struct {
	URL          string `json:"url"`
	Signin       string `json:"signin"`
	Token        string `json:"token"`
	ViewerSignin string `json:"viewer_signin"`
	DeviceCode   string `json:"device_code_example"` // the user code of a computer waiting for approval
	Drive        string `json:"drive,omitempty"`     // the main drive of the team or setup seed
	SetupCode    string `json:"setup_code,omitempty"`
	busy         func(int)
}

// clock is the server's time. It stands still where the seed puts it, so that
// history lies in the past, and follows real time once released.
type clock struct{ at atomic.Int64 }

func (c *clock) Now() time.Time {
	if at := c.at.Load(); at != 0 {
		return time.Unix(0, at)
	}
	return time.Now()
}

func (c *clock) set(t time.Time) { c.at.Store(t.UnixNano()) }

func (c *clock) release() { c.at.Store(0) }

// seeder writes history. It panics on a refusal, which seed turns into an error.
type seeder struct {
	srv   *server.Server
	clock *clock
	now   time.Time
}

func check[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

// seed fills a new data folder. base is the address the server answers at.
func seed(srv *server.Server, clock *clock, base, kind string) (start started, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("seed %s: %v", kind, p)
		}
	}()
	ctx := context.Background()
	if kind == "setup" {
		owner := check(srv.SetupOwner(ctx, "Owner", "Server"))
		account := check(srv.Account(owner.Secret))
		drive := check(account.CreateDrive(ctx, "Drive"))
		return started{URL: base, Drive: drive.ID}, nil
	}
	sd := &seeder{srv: srv, clock: clock, now: time.Now().Add(-21 * 24 * time.Hour)}
	if kind == "team" {
		sd.now = time.Now().Add(-teamSpan)
	}
	clock.set(sd.now)
	owner := check(srv.Store.Setup(ctx, "Ana Ruiz", "Ana's MacBook")).Secret
	account := check(srv.Account(owner))
	ana := check(account.Me(ctx)).User
	viewer := sd.person("Mei Lin")
	var made started
	switch kind {
	case "demo":
		sd.demo(account, owner, ana, viewer)
	case "empty":
		drive := check(account.CreateDrive(ctx, "Field notes"))
		must(account.SetMember(ctx, drive.ID, viewer.ID, api.Viewer))
	case "many":
		drive := check(account.CreateDrive(ctx, "Archive"))
		sd.many(check(account.Open(ctx, drive.ID)))
		must(account.SetMember(ctx, drive.ID, viewer.ID, api.Viewer))
	case "team":
		made.Drive, made.busy = sd.team(account, owner, ana, viewer)
	default:
		return start, fmt.Errorf("unknown seed %q: use demo, empty, many, setup or team", kind)
	}
	clock.release()
	signin := func(secret string) string {
		code, _, err := check(srv.Store.Account(secret, "")).SignInLink(ctx, 24*time.Hour)
		must(err)
		return base + "/signin#" + code
	}
	device := check(srv.Store.StartDevice(ctx, "bonito on studio", "192.168.1.24"))
	return started{
		URL: base, Token: owner, Signin: signin(owner),
		ViewerSignin: signin(sd.token(viewer.ID, "Mei's laptop", api.DeviceToken)),
		DeviceCode:   device.UserCode,
		Drive:        made.Drive, busy: made.busy,
	}, nil
}

func (sd *seeder) person(name string) api.User {
	return check(sd.srv.Store.AddUser(context.Background(), api.User{Name: name}))
}

func (sd *seeder) token(userID, label string, kind api.TokenKind) string {
	return check(sd.srv.Store.Issue(context.Background(), userID, api.TokenRequest{Label: label, Kind: kind})).Secret
}

// many writes 10,000 files in one folder, and one deep path.
func (sd *seeder) many(drive api.Drive) {
	w := writer{sd, drive}
	content := check(api.Upload(context.Background(), drive, strings.NewReader("station,ok\n")))
	var ops []api.Op
	add := func(path string) {
		ops = append(ops, api.Op{Kind: api.OpPut, Path: path, Content: content})
		if len(ops) == api.MaxOps {
			w.commit("", "Import readings", ops...)
			ops = nil
		}
	}
	for i := range 10000 {
		add(fmt.Sprintf("readings/reading-%05d.txt", i))
	}
	deep := "deep"
	for i := range 30 {
		deep += fmt.Sprintf("/level-%02d", i+1)
		add(deep + "/note.txt")
	}
	w.commit("", "Import readings", ops...)
}

// writer is one person or agent in one drive.
type writer struct {
	*seeder
	drive api.Drive
}

func (sd *seeder) writer(secret, drive string) writer {
	account := check(sd.srv.Account(secret))
	return writer{sd, check(account.Open(context.Background(), drive))}
}

// commit moves the clock on by some hours and applies the ops.
func (w writer) commit(session, message string, ops ...api.Op) api.CommitResult {
	w.now = w.now.Add(16 * time.Hour)
	if w.now.After(time.Now()) {
		w.now = time.Now()
	}
	w.clock.set(w.now)
	return check(w.drive.Commit(context.Background(), api.CommitRequest{Key: api.NewKey(), Session: session, Message: message, Ops: ops}))
}

func (w writer) rev(path string) int64 {
	e, err := w.drive.Stat(context.Background(), path)
	if api.CodeOf(err) == api.CodeNotFound {
		return 0
	}
	return check(e, err).Rev
}

// put writes over whatever is at the path now.
func (w writer) put(path, data string) api.Op {
	content := check(api.Upload(context.Background(), w.drive, strings.NewReader(data)))
	return api.Op{Kind: api.OpPut, Path: path, Base: w.rev(path), Content: content}
}

func (w writer) remove(path string) api.Op {
	e := check(w.drive.Stat(context.Background(), path))
	base := e.Rev
	if e.Kind == api.Folder {
		base = check(w.drive.Info(context.Background())).Seq
	}
	return api.Op{Kind: api.OpDelete, Path: path, Base: base}
}

func (sd *seeder) demo(account api.Account, owner string, ana, mei api.User) {
	ctx := context.Background()
	tom := sd.person("Tom Becker")
	notes := check(account.CreateDrive(ctx, "Field notes")).ID
	studio := check(account.CreateDrive(ctx, "Studio")).ID
	for _, drive := range []string{notes, studio} {
		must(account.SetMember(ctx, drive, tom.ID, api.Editor))
		must(account.SetMember(ctx, drive, mei.ID, api.Editor))
	}

	tomDevice := sd.token(tom.ID, "Tom's ThinkPad", api.DeviceToken)
	codexAgent := sd.token(tom.ID, "Codex on build-1", api.AgentToken)
	a := sd.writer(owner, notes)
	t := sd.writer(tomDevice, notes)
	m := sd.writer(sd.token(mei.ID, "Mei's laptop", api.DeviceToken), notes)
	claude := sd.writer(sd.token(ana.ID, "Claude Code on studio", api.AgentToken), notes)
	codex := sd.writer(codexAgent, notes)

	a.commit("", "Start the field notes",
		a.put("README.md", readme), a.put("Plan/Roadmap.md", roadmap(1)), a.put("Plan/Tasks.md", tasks),
		a.put("Plan/Budget.csv", "item,cost,owner\nSensors,4200,Ana\nTravel,1800,Tom\nStorage,240,Mei\n"),
		a.put("Surveys/2026/readings.csv", readings()), a.put("Surveys/2026/sites.json", sites))
	t.commit("", "Add the collection scripts",
		t.put("Scripts/collect.py", python), t.put("Scripts/upload.go", golang), t.put("Scripts/chart.ts", typescript),
		t.put("Scripts/requirements.txt", "httpx==0.28\npandas==2.3\n"), t.put("Scripts/Makefile", "test:\n\tgo test ./...\n"))
	marsh, station := pictures()
	m.commit("", "Photos, sound and the permit",
		m.put("Media/marsh at dawn.png", marsh), m.put("Media/station 4.jpg", station),
		m.put("Media/bittern call.wav", wave()), m.put("Permits/site permit.pdf", pdf()),
		m.put("Media/map.svg", svg), m.put("Exports/summary.html", page))
	codex.commit("codex-7f3a", "Save the sync log",
		codex.put("Logs/sync.log", logLines()), codex.put("Logs/empty.log", ""),
		codex.put("Exports/station.bin", string(binaryData())), codex.put("Exports/cache.dat", "\x00\x01\x02\xff"))

	var pages []api.Op
	for station := 1; station <= 6; station++ {
		pages = append(pages, t.put(fmt.Sprintf("Stations/station %d.md", station), fmt.Sprintf("# Station %d\n\nCheck the logger and count for ten minutes.\n", station)))
	}
	t.commit("", "One page per station", pages...)
	pages = nil
	for day := range 8 {
		date := time.Date(2026, 10, 5+7*day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		pages = append(pages, a.put("Meetings/"+date+".md", "# "+date+"\n\n- [x] Readings copied\n- [ ] Next visit booked\n"))
	}
	a.commit("", "Meeting notes so far", pages...)

	for version := 2; version <= 11; version++ {
		who := []writer{claude, a, codex, t}[version%4]
		session := ""
		switch version % 4 {
		case 0:
			session = "claude-41c9"
		case 2:
			session = "codex-7f3a"
		}
		who.commit(session, fmt.Sprintf("Roadmap, version %d", version), who.put("Plan/Roadmap.md", roadmap(version)))
	}

	var odd []api.Op
	for _, name := range []string{
		"🦆 duck counts 🌿.md", "湿地调查笔记.md", "ملاحظات ميدانية.md", `the "quiet" site.txt`,
		"<img src=x onerror=alert(1)>.txt", strings.Repeat("very-long-name-", 13) + "x.txt",
		"# hashes.txt", "100%20 sure.txt", "why? because.txt",
	} {
		odd = append(odd, m.put("Odd names/"+name, "# "+name+"\n\nA name to test with.\n"))
	}
	m.commit("", "Names that need care", odd...)

	var six []api.Op
	for i, name := range []string{"overview", "methods", "birds", "water", "plants", "next steps"} {
		six = append(six, claude.put(fmt.Sprintf("Report/%d %s.md", i+1, name), "# "+name+"\n\nDraft from the season's readings.\n"))
	}
	claude.commit("claude-9b2e", "Draft the season report in six parts", six...)

	// Two writers change the same line of the same revision; the later one gets a conflict copy.
	for _, edit := range []struct{ path, line, ana, codex string }{
		{"Plan/Tasks.md", "- [ ] Replace the battery at station 4", "- [x] Replace the battery at station 4", "- [ ] Replace the battery and logger at station 4"},
		{"README.md", "Shared notes from the marsh survey.", "Shared notes from the 2026 marsh survey.", "Notes shared by the marsh survey team."},
		{"Scripts/collect.py", "return sum(values) / len(values)", "return round(sum(values) / len(values), 1)", "return sum(values) / max(len(values), 1)"},
	} {
		path := edit.path
		text := check(readAll(a.drive, path))
		late := codex.put(path, strings.Replace(text, edit.line, edit.codex, 1))
		late.OnConflict = api.Copy
		a.commit("", "Update "+path, a.put(path, strings.Replace(text, edit.line, edit.ana, 1)))
		if got := codex.commit("codex-c04d", "Sync offline edit", late).Results[0].Outcome; got != api.Copied {
			panic(fmt.Sprintf("%s: the late edit was %s, not copied", path, got))
		}
	}

	t.commit("", "", t.put("Drafts/old plan.md", "# Old plan\n"), t.put("Drafts/ideas.md", "# Ideas\n"),
		t.put("Drafts/scratch/numbers.txt", "1\n2\n3\n"), t.put("Surveys/2025 summary.md", "# 2025\n"), t.put("notes to self.txt", "call the ranger\n"))
	t.commit("", "Drop last year's summary", t.remove("Surveys/2025 summary.md"))
	m.commit("", "Tidy up", m.remove("notes to self.txt"), m.remove("Exports/cache.dat"))
	a.commit("", "Delete the old drafts", a.remove("Drafts"))

	s := sd.writer(owner, studio)
	st := sd.writer(codexAgent, studio)
	s.commit("", "Set up the studio drive",
		s.put("Brand/voice.md", "# Voice\n\nPlain and short.\n"), s.put("Brand/colors.json", `{"ink": "#1b1f24", "reed": "#7a8b4f"}`+"\n"),
		s.put("Brand/logo.svg", strings.Replace(svg, "Marsh map", "Logo", 1)), s.put("Website/index.html", page),
		s.put("Website/style.css", "body { font-family: serif; }\n"), s.put("Website/app.js", "console.log(\"hello\");\n"))
	st.commit("codex-2d18", "Add posters and captions",
		st.put("Posters/spring.png", marsh), st.put("Posters/autumn.jpg", station),
		st.put("Posters/captions.md", "| Poster | Caption |\n|---|---|\n| Spring | Listen first |\n| Autumn | Count twice |\n"),
		st.put("Talks/outline.md", "# Talk\n\n1. The marsh\n2. The readings\n3. What changed\n"))
	must(account.SetMember(ctx, notes, mei.ID, api.Viewer))
	must(account.SetMember(ctx, studio, mei.ID, api.Viewer))
}

func readAll(d api.Drive, path string) (string, error) {
	e, err := d.Stat(context.Background(), path)
	if err != nil {
		return "", err
	}
	_, data, err := api.ReadFile(context.Background(), d, e.ID, 0, api.BlockSize)
	return string(data), err
}

const readme = `# Field notes

Shared notes from the marsh survey. Start with the [roadmap](Plan/Roadmap.md).

| Station | Watcher | Visits |
|---------|---------|-------:|
| North   | Ana     |     12 |
| Reed bed| Tom     |      9 |

## How we work

- [x] One folder per season
- [ ] Photos named by station

` + "```sh\nbonito mount \"Field notes\" ~/notes\n```\n"

const tasks = `# Tasks

- [x] Renew the permit
- [ ] Replace the battery at station 4
- [ ] Send the spring numbers to the county
`

func roadmap(version int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Roadmap\n\nVersion %d.\n\n| Month | Goal |\n|---|---|\n", version)
	months := []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
	for i := range min(version+1, len(months)) {
		fmt.Fprintf(&b, "| %s | Visit %d stations |\n", months[i], 3+i)
	}
	return b.String()
}

func readings() string {
	var b strings.Builder
	b.WriteString("date,station,temperature_c,ph,birds,note\n")
	day := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	for i := range 200 {
		note := ""
		if i%23 == 0 {
			note = `"windy, low visibility"`
		}
		fmt.Fprintf(&b, "%s,%d,%.1f,%.2f,%d,%s\n", day.AddDate(0, 0, i).Format(time.DateOnly), i%6+1, 9+8*math.Sin(float64(i)/31), 6.8+float64(i%7)/20, (i*7)%41, note)
	}
	return b.String()
}

const sites = `{
  "sites": [
    {"id": 1, "name": "North", "lat": 52.481, "lon": 4.812, "active": true},
    {"id": 4, "name": "Reed bed", "lat": 52.477, "lon": 4.829, "active": false}
  ]
}
`

const python = `import csv
from pathlib import Path


def mean_temperature(path: Path) -> float:
    with path.open() as f:
        values = [float(row["temperature_c"]) for row in csv.DictReader(f)]
    return sum(values) / len(values)
`

const golang = `package main

import "fmt"

func main() {
	for station := 1; station <= 6; station++ {
		fmt.Printf("uploading station %d\n", station)
	}
}
`

const typescript = `type Reading = { date: string; birds: number };

export function busiest(readings: Reading[]): Reading | undefined {
  return [...readings].sort((a, b) => b.birds - a.birds)[0];
}
`

// svg and page try to run script; the console must never let them.
const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 80">
  <rect width="120" height="80" fill="#dfe8d8"/>
  <path d="M0 55 Q30 40 60 55 T120 50 V80 H0Z" fill="#7aa0b8"/>
  <text x="8" y="16" font-size="10">Marsh map</text>
  <script>document.title="owned"</script>
</svg>
`

const page = `<!doctype html>
<meta charset="utf-8">
<title>Season summary</title>
<h1>Season summary</h1>
<p style="color: #3a5">41 species seen.</p>
<script>document.title="owned"</script>
<img src="x" onerror="document.title='owned'">
`

func logLines() string {
	var b strings.Builder
	start := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
	for i := range 5000 {
		fmt.Fprintf(&b, "%s INFO station=%d sent=%d bytes=%d\n", start.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), i%6+1, i, 512+i%97)
	}
	return b.String()
}

func binaryData() []byte {
	data := make([]byte, 90<<10)
	for i := range data {
		data[i] = byte(i*31 + i>>8)
	}
	return data
}

func pictures() (string, string) {
	img := image.NewRGBA(image.Rect(0, 0, 640, 420))
	for y := range 420 {
		for x := range 640 {
			c := color.RGBA{uint8(220 - y/3), uint8(200 - y/4), uint8(170 + x/16), 255}
			if y > 270+int(14*math.Sin(float64(x)/40)) {
				c = color.RGBA{uint8(40 + x/20), uint8(90 + (x+y)%30), 70, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var marsh, station bytes.Buffer
	must(png.Encode(&marsh, img))
	must(jpeg.Encode(&station, img, nil))
	return marsh.String(), station.String()
}

// wave is one second of a falling tone, 8 kHz mono.
func wave() string {
	const rate = 8000
	var b bytes.Buffer
	le := binary.LittleEndian
	b.WriteString("RIFF")
	b.Write(le.AppendUint32(nil, 36+rate*2))
	b.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(1), uint32(rate), uint32(rate * 2), uint16(2), uint16(16)} {
		binary.Write(&b, le, v)
	}
	b.WriteString("data")
	b.Write(le.AppendUint32(nil, rate*2))
	for i := range rate {
		at := float64(i) / rate
		binary.Write(&b, le, int16(9000*math.Sin(2*math.Pi*(700-200*at)*at)*(1-at)))
	}
	return b.String()
}

func pdf() string {
	text := "BT /F1 24 Tf 72 720 Td (Site permit 2026) Tj /F1 12 Tf 0 -28 Td (Survey access to the marsh, stations 1 to 6.) Tj ET"
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(text), text),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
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
