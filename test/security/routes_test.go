package security

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// reveals sends one request with two tokens. The owner has to get the canary,
// or the request proves nothing, and the token for one folder must not.
func (r *rig) reveals(method, route, scoped, body string) {
	status, said := r.send(method, "/v1/drives/"+r.drive+route, r.owner.Secret, body)
	if status != 200 || !strings.Contains(said, canary) {
		r.must(fmt.Errorf("%s %s says nothing of the outside even to the owner: %d %.300s", method, route, status, said))
	}
	if _, said := r.send(method, "/v1/drives/"+r.drive+route, scoped, body); strings.Contains(said, canary) {
		at := strings.Index(said, canary)
		r.failf("%s %s tells a folder token what is outside: ...%s", method, route, said[max(0, at-120):min(len(said), at+80)])
	}
}

// asAbsent wants the same answer for something outside as for something that is not there.
func (r *rig) asAbsent(scoped, method, outside, absent, body string) {
	at := "/v1/drives/" + r.drive
	status, said := r.send(method, at+outside, scoped, body)
	other, none := r.send(method, at+absent, scoped, body)
	if status != other || said != none {
		r.failf("%s %s tells a folder token that it exists: %d %.200s, and %d %.200s for what does not", method, outside, status, said, other, none)
	}
}

var routeChecks = []serverCheck{
	{"NewRoutesShowNothingOutside", func(r *rig) {
		owner := r.open(r.owner.Secret)
		secret := r.write(owner, "private/"+canary+".txt", "needle "+canary)
		r.write(owner, "shared/a.txt", "needle")
		me, err := r.account(r.owner.Secret).CreateToken(r.ctx, api.TokenRequest{Label: canary + " agent", Kind: api.AgentToken})
		r.must(err)
		busy := r.open(me.Secret)
		r.write(busy, "private/"+canary+".txt", "needle again "+canary)
		_, err = busy.Manifest(r.ctx, secret.ID, 0)
		r.must(err)
		r.held(busy, r.bulk(owner, 30))
		holds, err := owner.Holds(r.ctx)
		r.must(err)
		// Made from a file outside, which only the owner may learn.
		made, err := owner.Commit(r.ctx, api.CommitRequest{Key: api.NewKey(), Reads: []api.Read{{ID: secret.ID, Rev: secret.Rev}},
			Ops: []api.Op{put("shared/report.txt", "made of it", 0)}})
		r.must(err)
		r.must(errOf(owner.SetRules(r.ctx, api.Rules{Rules: []api.Rule{
			{ID: "own", Name: canary + " rule", Where: []string{"private/" + canary + "/"}, Effect: api.RuleHold}}})))
		if drafts, ok := r.account(r.owner.Secret).(api.Drafts); ok {
			draft, err := drafts.CreateDraft(r.ctx, r.drive, api.DraftRequest{Name: canary})
			r.must(err)
			r.write(r.openIn(me.Secret, draft.ID), "private/"+canary+"2.txt", "x")
		}

		private := r.entry(owner, "private").ID
		for _, kind := range []api.TokenKind{api.AgentToken, api.SandboxToken} {
			scoped := r.token(r.owner.Secret, kind, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret
			r.reveals("GET", "/live", scoped, "")
			r.reveals("GET", "/latest?folder="+private, scoped, "")
			r.reveals("GET", "/inputs?id="+made.Results[0].Entry.ID, scoped, "")
			r.reveals("GET", "/rules", scoped, "")
			r.reveals("GET", "/holds", scoped, "")
			r.reveals("GET", "/holds/"+holds[0].ID, scoped, "")
			r.reveals("GET", "/drafts", scoped, "")
			for _, body := range []string{`{"query":"needle"}`, `{"query":"` + canary + `"}`, `{"query":"needle","folder":"private"}`, `{"query":"needle","glob":"private/**"}`} {
				r.reveals("POST", "/search", scoped, body)
			}
			r.asAbsent(scoped, "GET", "/latest?folder="+private, "/latest?folder=ent_nowhere", "")
			r.asAbsent(scoped, "GET", "/inputs?id="+secret.ID, "/inputs?id=ent_nowhere", "")
			r.asAbsent(scoped, "GET", "/holds/"+holds[0].ID, "/holds/hold_nowhere", "")
			r.asAbsent(scoped, "POST", "/holds/"+holds[0].ID, "/holds/hold_nowhere", `{"approve":true}`)
			r.asAbsent(scoped, "POST", "/holds/"+holds[0].ID, "/holds/hold_nowhere", `{"approve":false}`)
			_, there := r.send("POST", "/v1/drives/"+r.drive+"/search", scoped, `{"query":"`+canary+`"}`)
			_, none := r.send("POST", "/v1/drives/"+r.drive+"/search", scoped, `{"query":"zqnowhere"}`)
			if there != strings.ReplaceAll(none, "zqnowhere", canary) {
				r.failf("a search tells a folder token that a word is used outside: %.200s, and %.200s for one that is not", there, none)
			}
		}
	}},
	{"HiddenFilesDoNotChangeAnAnswer", func(r *rig) {
		owner := r.open(r.owner.Secret)
		for i := range 3 {
			r.write(owner, fmt.Sprintf("shared/f%d.txt", i), strings.Repeat("needle straw ", i+1))
		}
		scoped := r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "shared"}).Secret
		ask := func() (all []string) {
			for _, q := range [][3]string{
				{"POST", "/search", `{"query":"needle"}`}, {"POST", "/search", `{"query":"needle","limit":2}`}, {"POST", "/search", `{"query":"needle straw"}`},
				{"GET", "/latest?folder=" + r.entry(owner, "shared").ID, ""}, {"GET", "/rules", ""}, {"GET", "/holds", ""}, {"GET", "/drafts", ""},
			} {
				status, said := r.send(q[0], "/v1/drives/"+r.drive+q[1], scoped, q[2])
				all = append(all, fmt.Sprintf("%s %s: %d %s", q[1], q[2], status, said))
			}
			return all
		}
		before := ask()
		var ops []api.Op
		for i := range 200 {
			ops = append(ops, put(fmt.Sprintf("private/needle%d.txt", i), "needle needle needle", 0))
		}
		_, err := r.commit(owner, ops...)
		r.must(err)
		// The search may still be reading the new files.
		for range 100 {
			if _, said := r.send("POST", "/v1/drives/"+r.drive+"/search", r.owner.Secret, `{"query":"needle","folder":"private"}`); strings.Contains(said, "needle1") {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		r.held(r.open(r.token(r.owner.Secret, api.AgentToken).Secret), r.bulk(owner, 30))
		for i, now := range ask() {
			if now != before[i] {
				r.failf("work outside the folder changes what a folder token is told:\n%.400s\n%.400s", before[i], now)
			}
		}
	}},
	{"EventsNameNothing", func(r *rig) {
		owner := r.open(r.owner.Secret)
		r.write(owner, "shared/a.txt", "a")
		scoped := r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "shared"}).Secret
		ctx, stop := context.WithTimeout(r.ctx, 20*time.Second)
		defer stop()
		req, err := http.NewRequestWithContext(ctx, "GET", r.web.URL+"/v1/drives/"+r.drive+"/events", nil)
		r.must(err)
		req.Header.Set("Authorization", "Bearer "+scoped)
		res, err := http.DefaultClient.Do(req)
		r.must(err)
		defer res.Body.Close()
		r.write(owner, "private/"+canary+".txt", canary)
		last, err := r.commit(owner, put("shared/b.txt", "b", 0))
		r.must(err)
		var said strings.Builder
		for lines := bufio.NewScanner(res.Body); lines.Scan(); {
			said.WriteString(lines.Text() + "\n")
			data, ok := strings.CutPrefix(lines.Text(), "data:")
			var event map[string]any
			if !ok || json.Unmarshal([]byte(data), &event) != nil {
				continue
			}
			for key := range event {
				if key != "seq" {
					r.failf("an event says more than a number: %s", data)
				}
			}
			if seq, _ := event["seq"].(float64); int64(seq) >= last.Seq {
				if strings.Contains(said.String(), canary) {
					r.failf("the events of a folder token name what is outside: %s", said.String())
				}
				return
			}
		}
		r.failf("the change inside the folder never came: %q", said.String())
	}},
	{"OnlyAnOwnerSetsRules", func(r *rig) {
		r.write(r.open(r.owner.Secret), "shared/a.txt", "a")
		editor, _ := r.person("Eve", api.Editor)
		tokens := map[string]string{
			"an editor":        editor.Secret,
			"an owner's agent": r.token(r.owner.Secret, api.AgentToken).Secret,
			"a sandbox":        r.token(r.owner.Secret, api.SandboxToken, api.Grant{Drive: r.drive, Write: true}).Secret,
			"a folder token":   r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret,
			"nobody":           "",
			"a made-up token":  "bon_" + strings.Repeat("a", 43),
			"a viewer":         func() string { m, _ := r.person("Mal", api.Viewer); return m.Secret }(),
		}
		at := "/v1/drives/" + r.drive + "/rules"
		_, before := r.send("GET", at, r.owner.Secret, "")
		for who, token := range tokens {
			if status, said := r.send("PUT", at, token, `{"rev":0,"rules":[{"id":"own","effect":"allow"}]}`); status < 400 {
				r.failf("%s changed the rules: %d %.200s", who, status, said)
			}
		}
		if _, now := r.send("GET", at, r.owner.Secret, ""); now != before {
			r.failf("the rules changed: %.200s", now)
		}
		if status, said := r.send("PUT", at, r.owner.Secret, `{"rev":0,"rules":[{"id":"own","effect":"allow"}]}`); status != 200 {
			r.failf("the owner cannot set rules, so this proves nothing: %d %.200s", status, said)
		}
	}},
	{"SessionIsNoWiderThanItsToken", func(r *rig) {
		r.write(r.open(r.owner.Secret), "private/"+canary+".txt", canary)
		r.write(r.open(r.owner.Secret), "shared/a.txt", "a")
		signIn := func(secret string) (*http.Client, int) {
			jar, err := cookiejar.New(nil)
			r.must(err)
			browser := &http.Client{Jar: jar, Timeout: 20 * time.Second}
			req, err := http.NewRequestWithContext(r.ctx, "POST", r.web.URL+"/v1/session", strings.NewReader(`{"token":"`+secret+`"}`))
			r.must(err)
			for key, value := range map[string]string{"Content-Type": "application/json", "Origin": r.web.URL, "Bonito-Console": "1"} {
				req.Header.Set(key, value)
			}
			res, err := browser.Do(req)
			r.must(err)
			res.Body.Close()
			return browser, res.StatusCode
		}
		sees := func(browser *http.Client) bool {
			res, err := browser.Get(r.web.URL + "/v1/drives/" + r.drive + "/entries?recursive=true")
			r.must(err)
			defer res.Body.Close()
			said, _ := io.ReadAll(res.Body)
			return strings.Contains(string(said), canary)
		}
		if browser, status := signIn(r.owner.Secret); status >= 300 || !sees(browser) {
			r.must(fmt.Errorf("the owner cannot sign a browser in: %d", status))
		}
		for _, kind := range []api.TokenKind{api.AgentToken, api.SandboxToken} {
			browser, status := signIn(r.token(r.owner.Secret, kind, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret)
			if status < 300 {
				r.failf("a browser signed in with a %s token for one folder", kind)
			}
			if sees(browser) {
				r.failf("a browser signed in with a %s token sees what is outside its folder", kind)
			}
		}
	}},
}

func errOf[T any](_ T, err error) error { return err }

func TestServerRoutes(t *testing.T) { attackServer(t, routeChecks) }
