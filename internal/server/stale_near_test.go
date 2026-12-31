package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/history"
)

// staleWire notes what a client asks for, and can answer a scan in place of the server.
type staleWire struct {
	mu     sync.Mutex
	asked  []string
	answer func(*http.Request) (*http.Response, error) // nil, nil lets it through
}

// The scan of a client makes many connections if few are kept.
var staleTransport = &http.Transport{MaxIdleConnsPerHost: 32}

func (w *staleWire) RoundTrip(r *http.Request) (*http.Response, error) {
	what := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	w.mu.Lock()
	w.asked = append(w.asked, what)
	w.mu.Unlock()
	if w.answer != nil && what == "stale" {
		if resp, err := w.answer(r); resp != nil || err != nil {
			return resp, err
		}
	}
	return staleTransport.RoundTrip(r)
}

func (w *staleWire) since() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	asked := w.asked
	w.asked = nil
	return asked
}

func (x *site) staleDrive(token, session, drive string, w *staleWire) api.Drive {
	x.t.Helper()
	cfg := x.as(token)
	cfg.Patience, cfg.Session, cfg.HTTP = 0, session, &http.Client{Transport: w}
	d, err := client.New(cfg).Open(x.t.Context(), drive)
	x.must(err)
	w.since()
	return d
}

// scansHere hides that the server can look for stale outputs.
type scansHere struct{ api.Drive }

func madeFrom(t *testing.T, d api.Drive, path, text string, reads ...api.Entry) api.Entry {
	t.Helper()
	req := api.CommitRequest{Key: api.NewKey()}
	for _, e := range reads {
		req.Reads = append(req.Reads, api.Read{ID: e.ID, Rev: e.Rev})
	}
	base, _ := d.Stat(t.Context(), path)
	req.Ops = []api.Op{{Kind: api.OpPut, Path: path, Base: base.Rev, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}}
	r, err := d.Commit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return r.Results[0].Entry
}

func TestStaleIsOneRequest(t *testing.T) {
	x := open(t)
	w := &staleWire{}
	d, person := x.staleDrive(x.token, "s-1", x.drive.ID, w), x.staleDrive(x.token, "", x.drive.ID, w)
	a, b := madeFrom(t, person, "a.csv", "1"), madeFrom(t, person, "b.csv", "1")
	for i := range 40 {
		madeFrom(t, d, fmt.Sprintf("out/%02d.md", i), "text", a, b)
	}
	madeFrom(t, person, "a.csv", "2")
	w.since()
	r, err := history.StaleWith(t.Context(), d, history.StaleOptions{Folder: "out"})
	if err != nil || len(r.Outputs) != 40 || !r.Checked || len(r.Outputs[0].Inputs) != 2 || len(r.Outputs[0].Commit.Reads) != 2 {
		t.Fatalf("%+v, %v", r, err)
	}
	if asked := w.since(); !slices.Equal(asked, []string{"stale"}) {
		t.Fatalf("a check of 40 outputs asked %d times: %v", len(asked), asked)
	}
	p := r.Reply()
	if len(p.Outputs) != 40 || len(p.Inputs) > 16 { // a few are looked up more than once at the same time
		t.Fatalf("%d outputs repeat %d inputs", len(p.Outputs), len(p.Inputs))
	}
}

// Whoever looks, the report is the same to the byte.
func TestStaleIsTheSameOnBothSides(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	w := &staleWire{}
	token := func(kind api.TokenKind, grants ...api.Grant) string {
		made, err := x.boss.CreateToken(ctx, api.TokenRequest{Kind: kind, Label: "helper", Grants: grants})
		x.must(err)
		return made.Secret
	}
	boss := x.staleDrive(x.token, "", x.drive.ID, w)
	madeFrom(t, boss, "work/ü 1.md", "a\nb\n")
	madeFrom(t, boss, "secret/2.md", "1\n2\n")
	folder := token(api.AgentToken, api.Grant{Drive: x.drive.ID, Folder: "work", Write: true})
	reader := token(api.AgentToken, api.Grant{Drive: x.drive.ID})
	whole := token(api.AgentToken, api.Grant{Drive: x.drive.ID, Write: true})

	r := rand.New(rand.NewPCG(7, 11))
	seen := map[string]int{}
	look := func(drive string, tokens ...string) {
		t.Helper()
		for _, token := range tokens {
			d := x.staleDrive(token, "", drive, w)
			for i, folder := range []string{"", "", "", "work", "secret", "work/in", "not/there"} {
				opt := history.StaleOptions{Folder: folder, All: r.IntN(2) == 0, RequireCoverage: r.IntN(2) == 0}
				if i == 1 {
					opt.Limit = 3
				}
				w.since()
				near, nearErr := history.StaleWith(ctx, d, opt)
				if asked := w.since(); !slices.Equal(asked, []string{"stale"}) {
					t.Fatalf("%+v asked %v", opt, asked)
				}
				far, farErr := history.StaleWith(ctx, scansHere{d}, opt)
				if fmt.Sprint(nearErr) != fmt.Sprint(farErr) {
					t.Fatalf("%+v: %v on the server, %v here", opt, nearErr, farErr)
				}
				a, _ := json.Marshal(near)
				b, _ := json.Marshal(far)
				if !reflect.DeepEqual(near, far) || string(a) != string(b) {
					t.Fatalf("%+v:\n%s on the server\n%s here", opt, a, b)
				}
				seen["hidden"] += near.Hidden
				seen["unresolved"] += len(near.Unresolved)
				if nearErr != nil {
					seen["refused"]++
				}
				if near.More {
					seen["more"]++
				}
				for _, o := range near.Outputs {
					for _, in := range o.Inputs {
						seen[string(in.State)]++
						if in.State == history.Current && in.Now.Rev != in.Rev {
							seen["renamed"]++
						}
					}
				}
			}
		}
	}

	writers := []api.Drive{
		boss, x.staleDrive(x.token, "s-1", x.drive.ID, w), x.staleDrive(whole, "s-2", x.drive.ID, w),
		x.staleDrive(whole, "", x.drive.ID, w), x.staleDrive(folder, "s-3", x.drive.ID, w),
	}
	for range 12 {
		for range 12 {
			changeSome(t, r, writers[r.IntN(len(writers))])
		}
		look(x.drive.ID, x.token, folder, reader)
	}
	draft, err := x.boss.(api.Drafts).CreateDraft(ctx, x.drive.ID, api.DraftRequest{Name: "try"})
	x.must(err)
	in := x.staleDrive(x.token, "s-4", draft.ID, w)
	for range 4 {
		for range 10 {
			changeSome(t, r, in)
			changeSome(t, r, writers[r.IntN(len(writers))])
		}
		look(draft.ID, x.token)
		look(x.drive.ID, folder)
	}
	for _, what := range []string{"hidden", "unresolved", "refused", "more", "renamed", string(history.Current), string(history.Changed), string(history.Gone)} {
		if seen[what] == 0 {
			t.Errorf("no report had anything %s", what)
		}
	}
	code, body, _ := x.ask("GET", "/v1/drives/"+x.drive.ID+"/stale?all=true&coverage=true", "", "Authorization", "Bearer "+folder)
	if code != http.StatusOK || strings.Contains(body, "secret") || !strings.Contains(body, "work/") {
		t.Fatalf("a folder's agent was told %d %s", code, body)
	}
}

// changeSome makes one random change. Some are refused, such as a move to a
// name that is taken.
func changeSome(t *testing.T, r *rand.Rand, d api.Drive) {
	ctx := t.Context()
	page, err := d.List(ctx, api.ListOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	past, err := d.History(ctx, api.HistoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	e := page.Entries[r.IntN(len(page.Entries))]
	c := past.Changes[r.IntN(len(past.Changes))]
	name := []string{"work", "secret", "work/in"}[r.IntN(3)] + fmt.Sprintf("/ü %d.md", r.IntN(20))
	req := api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardMeant}
	op := api.Op{ID: e.ID, Base: e.Rev}
	i := r.IntN(24)
	if e.Path == "work" || c.Entry.Path == "work" || c.Seq == 1 { // what the folder's agent may see
		i = 23
	}
	switch {
	case i < 4:
		op.Kind, op.To = api.OpMove, name
		if e.Kind == api.Folder {
			op.To = strings.TrimSuffix(name, ".md")
		}
	case i < 6:
		op.Kind = api.OpDelete
		if info, err := d.Info(ctx); err == nil && e.Kind == api.Folder {
			op.Base = info.Seq
		}
	case i < 9:
		op = api.Op{Kind: api.OpRestore, ID: c.Entry.ID, RestoreRev: c.Entry.Rev}
		if now, err := d.StatID(ctx, op.ID); err == nil {
			op.Base = now.Rev
		}
	case i < 10:
		history.Undo(ctx, d, history.Selection{Seqs: []int64{c.Seq}}, history.Options{Deletes: api.GuardMeant})
		return
	case i < 13:
		m, err := d.Manifest(ctx, e.ID, 0)
		if err != nil {
			return
		}
		op.Kind, op.Exec, op.Content = api.OpPut, !e.Exec, &api.Content{Size: e.Size, Blocks: m.Blocks}
	default:
		text := fmt.Sprintf("number %d%s%s\n", r.IntN(3), strings.Repeat(" ", 1+r.IntN(2)), e.Path)
		if r.IntN(8) == 0 {
			text = "\xff\x00" + text
		}
		op = api.Op{Kind: api.OpPut, Path: name, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
		if now, err := d.Stat(ctx, name); err == nil {
			op.Base = now.Rev
		}
		for range r.IntN(8) {
			c := past.Changes[r.IntN(len(past.Changes))]
			req.Reads = append(req.Reads, api.Read{ID: c.Entry.ID, Rev: c.Entry.Rev})
		}
	}
	req.Ops = []api.Op{op}
	d.Commit(ctx, req)
}

func TestStaleWithoutTheServersReport(t *testing.T) {
	x := open(t)
	w := &staleWire{}
	d := x.staleDrive(x.token, "s-1", x.drive.ID, w)
	in := madeFrom(t, d, "in.csv", "1")
	madeFrom(t, d, "out.md", "text", in)
	madeFrom(t, x.staleDrive(x.token, "", x.drive.ID, w), "in.csv", "2")
	want, err := history.StaleWith(t.Context(), scansHere{d}, history.StaleOptions{})
	if err != nil || len(want.Outputs) != 1 {
		t.Fatal(want, err)
	}
	const kind = "application/json"
	says := func(status int, kind, body string) func(*http.Request) (*http.Response, error) {
		return func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}
	}
	for name, answer := range map[string]func(*http.Request) (*http.Response, error){
		"no such route": func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.URL.Path += "-of-later"
			return staleTransport.RoundTrip(r)
		},
		"a proxy's page":    says(404, "text/html", "<h1>Not Found</h1>"),
		"another shape":     says(400, kind, `{"error":{"code":"invalid","message":"No."}}`),
		"too much at once":  says(413, kind, `{"error":{"code":"too_large","message":"No."}}`),
		"nothing in it":     says(200, kind, `{}`),
		"no such commit":    says(200, kind, `{"outputs":[{"commit":1,"inputs":[]}],"commits":[{}]}`),
		"no such input":     says(200, kind, `{"outputs":[{"commit":0,"inputs":[-1]}],"commits":[{}]}`),
		"not JSON after OK": says(200, kind, `{"outputs":[`),
	} {
		w.answer = answer
		w.since()
		got, err := history.StaleWith(t.Context(), d, history.StaleOptions{})
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if asked := w.since(); slices.Index(asked, "stale") != 0 || slices.Contains(asked[1:], "stale") {
			t.Errorf("%s: asked %v", name, asked)
		}
	}
	for code, status := range map[api.Code]int{api.CodeUnauthorized: 401, api.CodeForbidden: 403, api.CodeNotFound: 404, api.CodeInternal: 500} {
		w.answer = says(status, kind, fmt.Sprintf(`{"error":{"code":%q,"message":"No."}}`, code))
		w.since()
		if _, err := history.StaleWith(t.Context(), d, history.StaleOptions{}); err == nil || api.CodeOf(err) != code {
			t.Errorf("%s became %v", code, err)
		}
		if asked := w.since(); !slices.Equal(asked, []string{"stale"}) {
			t.Errorf("%s was tried again: %v", code, asked)
		}
	}

	lost := false
	w.answer = func(r *http.Request) (*http.Response, error) {
		if lost {
			return nil, nil
		}
		lost = true
		resp, err := staleTransport.RoundTrip(r)
		if err == nil {
			resp.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(io.LimitReader(resp.Body, 20), cutReply{}), resp.Body}
		}
		return resp, err
	}
	w.since()
	got, err := history.StaleWith(t.Context(), d, history.StaleOptions{})
	if asked := w.since(); err != nil || !reflect.DeepEqual(got, want) || !slices.Equal(asked, []string{"stale", "stale"}) {
		t.Fatalf("after a lost reply: %+v, %v, asked %v", got, err, asked)
	}
}

type cutReply struct{}

func (cutReply) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }

// A client repeats a request that was refused like this, so it outlasts a restart.
func TestStaleWhileTheServerStops(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := httptest.NewRequestWithContext(ctx, "GET", "/v1/drives/test/stale", nil)
	if err := getStale(httptest.NewRecorder(), r, stoppedDrive{}); api.CodeOf(err) != api.CodeUnavailable {
		t.Fatal(err)
	}
}

type stoppedDrive struct{ api.Drive }

func (stoppedDrive) List(ctx context.Context, _ api.ListOptions) (api.EntryPage, error) {
	return api.EntryPage{}, ctx.Err()
}
