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
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/history"
)

// wire notes what a client asks for, and can answer in place of the server.
type wire struct {
	mu     sync.Mutex
	asked  []string
	answer func(*http.Request) (*http.Response, error) // nil, nil lets it through
}

func (w *wire) RoundTrip(r *http.Request) (*http.Response, error) {
	what := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	w.mu.Lock()
	w.asked = append(w.asked, what)
	w.mu.Unlock()
	if w.answer != nil && what == "undo" {
		if resp, err := w.answer(r); resp != nil || err != nil {
			return resp, err
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (w *wire) since() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	asked := w.asked
	w.asked = nil
	return asked
}

func answered(status int, kind, body string) func(*http.Request) (*http.Response, error) {
	return func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
}

func (x *site) wired(token, session, drive string, w *wire) api.Drive {
	x.t.Helper()
	d, err := client.New(client.Config{URL: x.url, Token: token, Session: session, HTTP: &http.Client{Transport: w}}).Open(x.t.Context(), drive)
	x.must(err)
	w.since()
	return d
}

func (x *site) agentToken(grants ...api.Grant) string {
	x.t.Helper()
	token, err := x.boss.CreateToken(x.t.Context(), api.TokenRequest{Kind: api.AgentToken, Label: "helper", Grants: grants})
	x.must(err)
	return token.Secret
}

// plansHere hides that the server can plan an undo.
type plansHere struct{ api.Drive }

func review() history.Options { return history.Options{DryRun: true, Review: new(string)} }

func putText(d api.Drive, t *testing.T, path, text string) {
	t.Helper()
	base, _ := d.Stat(t.Context(), path)
	_, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{
		Kind: api.OpPut, Path: path, Base: base.Rev, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUndoPreviewIsOneRequest(t *testing.T) {
	x := open(t)
	w := &wire{}
	d := x.wired(x.token, "s-1", x.drive.ID, w)
	for i := range 40 {
		putText(d, t, fmt.Sprintf("f%02d.md", i), "new")
	}
	w.since()
	r, err := history.Undo(t.Context(), d, history.Selection{Session: "s-1"}, review())
	if err != nil || len(r.Done) != 40 || r.Review == "" {
		t.Fatalf("preview: %+v, %v", r, err)
	}
	if asked := w.since(); !slices.Equal(asked, []string{"undo"}) {
		t.Fatalf("a preview of 40 files asked %d times: %v", len(asked), asked)
	}
	// The details for a person come from files read on this side.
	o := review()
	o.Preview = &history.UndoPreview{}
	if _, err := history.Undo(t.Context(), d, history.Selection{Session: "s-1"}, o); err != nil || len(o.Preview.Actors) != 40 || slices.Contains(w.since(), "undo") {
		t.Fatalf("details: %d actors, %v", len(o.Preview.Actors), err)
	}
}

// Whoever plans, the plan and its review ID are the same, and what was
// reviewed on the server can be applied from here.
func TestUndoPreviewIsTheSameOnBothSides(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	w := &wire{}
	boss := x.wired(x.token, "", x.drive.ID, w)
	putText(boss, t, "work/ü 1.md", "a\nb\nc\nd\ne\nf\ng\nh\n")
	putText(boss, t, "other/2.md", "1\n2\n3\n4\n5\n6\n7\n8\n")
	folder := x.agentToken(api.Grant{Drive: x.drive.ID, Folder: "work", Write: true})
	reader := x.agentToken(api.Grant{Drive: x.drive.ID})
	draft, err := x.boss.(api.Drafts).CreateDraft(ctx, x.drive.ID, api.DraftRequest{Name: "try"})
	x.must(err)

	seen := map[history.Action]int{}
	r := rand.New(rand.NewPCG(4, 2))
	for day := range 16 {
		drive := x.drive.ID
		if day%4 == 3 {
			drive = draft.ID
		}
		session := fmt.Sprintf("s-%d", day)
		agent, person := x.wired(x.token, session, drive, w), x.wired(x.token, "other", drive, w)
		start := time.Now()
		for range 12 {
			d := agent
			if r.IntN(3) == 0 {
				d = person
			}
			act(r, d, t)
		}
		since := start.In(time.FixedZone("", 1172))
		for _, tc := range []struct {
			token string
			s     history.Selection
		}{
			{x.token, history.Selection{Session: session}},
			{x.token, history.Selection{Session: session, Since: &since, Folder: "work"}},
			{x.token, history.Selection{Session: session, Folder: "a\\b/../c"}},
			{x.token, history.Selection{Session: "nobody"}},
			{x.token, history.Selection{Session: "\xff"}},
			{x.token, history.Selection{Seqs: []int64{1 << 40}}},
			{folder, history.Selection{Session: session}},
			{reader, history.Selection{Session: session}},
		} {
			if drive == draft.ID && tc.token != x.token {
				continue
			}
			d := x.wired(tc.token, "", drive, w)
			for _, o := range []history.Options{{DryRun: true}, review()} {
				near, nearErr := history.Undo(ctx, d, tc.s, o)
				far, farErr := history.Undo(ctx, plansHere{d}, tc.s, o)
				if fmt.Sprint(nearErr) != fmt.Sprint(farErr) || api.CodeOf(nearErr) != api.CodeOf(farErr) {
					t.Fatalf("day %d, %+v: %v on the server, %v here", day, tc.s, nearErr, farErr)
				}
				if nearErr != nil {
					continue
				}
				a, _ := json.Marshal(near)
				b, _ := json.Marshal(far)
				if !reflect.DeepEqual(near, far) || string(a) != string(b) {
					t.Fatalf("day %d, %+v:\n%s on the server\n%s here", day, tc.s, a, b)
				}
				for _, step := range append(near.Done, near.Left...) {
					seen[step.Action]++
				}
			}
		}
		s := history.Selection{Session: session}
		plan, err := history.Undo(ctx, agent, s, review())
		if api.CodeOf(err) == api.CodeNotFound && err != nil {
			continue
		}
		x.must(err)
		s.Seqs = plan.Seqs
		made, err := history.Undo(ctx, agent, s, history.Options{Review: &plan.Review, Deletes: api.GuardMeant})
		if err != nil || fmt.Sprint(made.Done, made.Left) != fmt.Sprint(plan.Done, plan.Left) {
			t.Fatalf("day %d: planned\n%v\n%v\nmade\n%v\n%v\n%v", day, plan.Done, plan.Left, made.Done, made.Left, err)
		}
	}
	for _, action := range []history.Action{history.Restored, history.Reverted, history.Merged, history.Deleted, history.Moved, history.Left} {
		if seen[action] == 0 {
			t.Errorf("no plan had anything %s", action)
		}
	}
}

func act(r *rand.Rand, d api.Drive, t *testing.T) {
	page, err := d.List(t.Context(), api.ListOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	files := slices.DeleteFunc(page.Entries, func(e api.Entry) bool { return e.Kind != api.File })
	name := []string{"work", "other", "work/in"}[r.IntN(3)] + fmt.Sprintf("/ü %d.md", r.IntN(6))
	op := api.Op{Kind: api.OpPut, Path: name}
	text := "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"
	if i := r.IntN(10); len(files) > 2 && i > 1 {
		e := files[r.IntN(len(files))]
		op = api.Op{ID: e.ID, Base: e.Rev}
		switch {
		case i < 4:
			op.Kind, op.To = api.OpMove, name
		case i < 5:
			op.Kind = api.OpDelete
		default:
			op.Kind = api.OpPut
			m, err := d.Manifest(t.Context(), e.ID, 0)
			if err != nil {
				t.Fatal(err)
			}
			blocks, err := api.ReadBlocks(t.Context(), d, m.Blocks)
			if err != nil || len(blocks) != 1 {
				t.Fatal(len(blocks), err)
			}
			lines := strings.SplitAfter(string(blocks[0]), "\n")
			lines[r.IntN(max(1, len(lines)-1))] = fmt.Sprintf("line %d\n", r.IntN(1000))
			text = strings.Join(lines, "")
		}
	}
	if op.Kind == api.OpPut {
		op.Content = &api.Content{Size: int64(len(text)), Inline: []byte(text)}
	}
	// Some of these are refused, such as a move to a name that is taken.
	d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}, Deletes: api.GuardMeant})
}

func TestUndoPreviewWithoutTheServersPlan(t *testing.T) {
	x := open(t)
	w := &wire{}
	d := x.wired(x.token, "s-1", x.drive.ID, w)
	putText(d, t, "a.md", "one")
	putText(d, t, "b.md", "two")
	s := history.Selection{Session: "s-1"}
	want, err := history.Undo(t.Context(), plansHere{d}, s, review())
	x.must(err)
	const kind = "application/json"
	missing := func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Path += "-of-later"
		return http.DefaultTransport.RoundTrip(r)
	}
	wrongMethod := func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Path = strings.TrimSuffix(r.URL.Path, "undo") + "stat"
		return http.DefaultTransport.RoundTrip(r)
	}
	plan := func(change string) string {
		return `{"seqs":[1,2],"commits":[],"done":[],"left":[]` + change + `}`
	}
	for name, answer := range map[string]func(*http.Request) (*http.Response, error){
		"no such route":     missing,
		"another method":    wrongMethod,
		"a proxy's page":    answered(404, "text/html", "<h1>Not Found</h1>"),
		"another shape":     answered(400, kind, `{"error":{"code":"invalid","message":"The request body is not the JSON expected here: dry_run"}}`),
		"too large":         answered(413, kind, `{"error":{"code":"too_large","message":"That is more than 9 bytes."}}`),
		"nothing in it":     answered(200, kind, `{}`),
		"no review":         answered(200, kind, plan("")),
		"another version":   answered(200, kind, plan(fmt.Sprintf(`,"review":"abc","plan_version":%d`, history.PlanVersion+1))),
		"not JSON after OK": answered(200, kind, `{"seqs":[1`),
	} {
		w.answer = answer
		w.since()
		got, err := history.Undo(t.Context(), d, s, review())
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if asked := w.since(); slices.Index(asked, "undo") != 0 || slices.Contains(asked[1:], "undo") {
			t.Errorf("%s: asked %v", name, asked)
		}
	}
	refused := func(code api.Code, status int) func(*http.Request) (*http.Response, error) {
		return answered(status, kind, fmt.Sprintf(`{"error":{"code":%q,"message":"No."}}`, code))
	}
	for code, answer := range map[api.Code]func(*http.Request) (*http.Response, error){
		api.CodeUnauthorized: refused(api.CodeUnauthorized, 401),
		api.CodeForbidden:    refused(api.CodeForbidden, 403),
		api.CodeNotFound:     refused(api.CodeNotFound, 404),
		api.CodeInternal:     refused(api.CodeInternal, 500),
	} {
		w.answer = answer
		w.since()
		if _, err := history.Undo(t.Context(), d, s, review()); err == nil || api.CodeOf(err) != code {
			t.Errorf("%s became %v", code, err)
		}
		if asked := w.since(); !slices.Equal(asked, []string{"undo"}) {
			t.Errorf("%s was tried again: %v", code, asked)
		}
	}
	// This one is the real answer of the server.
	w.answer = nil
	_, err = history.Undo(t.Context(), d, history.Selection{Session: "nobody"}, review())
	if asked := w.since(); err == nil || api.CodeOf(err) != api.CodeNotFound || !slices.Equal(asked, []string{"undo"}) {
		t.Errorf("missing session: %v after %v", err, asked)
	}
}

func TestUndoPreviewAfterALostReply(t *testing.T) {
	x := open(t)
	w := &wire{}
	d := x.wired(x.token, "s-1", x.drive.ID, w)
	putText(d, t, "a.md", "one")
	s := history.Selection{Session: "s-1"}
	want, err := history.Undo(t.Context(), plansHere{d}, s, review())
	x.must(err)
	lost := 0
	w.answer = func(r *http.Request) (*http.Response, error) {
		if lost++; lost > 1 {
			return nil, nil
		}
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err == nil {
			resp.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(io.LimitReader(resp.Body, 20), broken{}), resp.Body}
		}
		return resp, err
	}
	w.since()
	got, err := history.Undo(t.Context(), d, s, review())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v, %v", got, err)
	}
	if asked := w.since(); !slices.Equal(asked, []string{"undo", "undo"}) {
		t.Fatalf("asked %v", asked)
	}
}

// A client repeats a request that was refused like this, so it outlasts a restart.
func TestUndoPreviewWhileTheServerStops(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for body, want := range map[string]int{`{"seqs":[1],"dry_run":true}`: http.StatusServiceUnavailable, `{"seqs":[1]}`: http.StatusInternalServerError} {
		r := httptest.NewRequestWithContext(ctx, "POST", "/v1/drives/test/undo", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if err := postUndo(w, r, stopped{}); err != nil {
			writeError(w, r, err)
		}
		if w.Code != want {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}

type stopped struct{ api.Drive }

func (stopped) Info(ctx context.Context) (api.DriveInfo, error) { return api.DriveInfo{}, ctx.Err() }

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }

func TestUndoPreviewThatIsOutOfDate(t *testing.T) {
	x := open(t)
	w := &wire{}
	d := x.wired(x.token, "s-1", x.drive.ID, w)
	person := x.wired(x.token, "", x.drive.ID, w)
	putText(d, t, "a.md", "one")
	s := history.Selection{Session: "s-1"}
	plan, err := history.Undo(t.Context(), d, s, review())
	x.must(err)
	s.Seqs = plan.Seqs
	putText(person, t, "a.md", "one and more")
	r, err := history.Undo(t.Context(), d, s, history.Options{Review: &plan.Review, Deletes: api.GuardMeant})
	if api.CodeOf(err) != api.CodeStale || err == nil || len(r.Commits) != 0 {
		t.Fatalf("applied a plan nobody saw: %+v, %v", r, err)
	}
	if e, err := d.Stat(t.Context(), "a.md"); err != nil || e.Deleted {
		t.Fatal(e, err)
	}
}
