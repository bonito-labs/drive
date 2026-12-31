package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

type fakeAccount struct {
	api.Account
	drives  []api.DriveInfo
	members []api.Membership
	invites []api.Invite
	tokens  []api.TokenInfo
	err     error
	calls   []string
	request api.TokenRequest
}

func (f *fakeAccount) call(format string, args ...any) error {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
	return f.err
}

func (f *fakeAccount) Drives(context.Context) ([]api.DriveInfo, error) { return f.drives, f.err }
func (f *fakeAccount) Users(context.Context) ([]api.User, error) {
	return nil, api.Errorf(api.CodeForbidden, "Only the server's admin can do this.")
}

func (f *fakeAccount) CreateDrive(_ context.Context, name string) (api.DriveInfo, error) {
	return api.DriveInfo{ID: "d9", Name: name}, f.call("create %s", name)
}
func (f *fakeAccount) RenameDrive(_ context.Context, d, name string) error {
	return f.call("rename %s %s", d, name)
}
func (f *fakeAccount) DeleteDrive(_ context.Context, d string) error { return f.call("delete %s", d) }
func (f *fakeAccount) Open(_ context.Context, d string) (api.Drive, error) {
	return nil, f.call("open %s", d)
}
func (f *fakeAccount) Members(context.Context, string) ([]api.Membership, error) {
	return f.members, f.err
}
func (f *fakeAccount) SetMember(_ context.Context, d, u string, r api.Role) error {
	return f.call("set %s %s %s", d, u, r)
}
func (f *fakeAccount) RemoveMember(_ context.Context, d, u string) error {
	return f.call("remove %s %s", d, u)
}
func (f *fakeAccount) Invites(context.Context, string) ([]api.Invite, error) { return f.invites, f.err }
func (f *fakeAccount) RevokeInvite(_ context.Context, d, i string) error {
	return f.call("revoke invite %s %s", d, i)
}
func (f *fakeAccount) Tokens(context.Context) ([]api.TokenInfo, error) { return f.tokens, f.err }
func (f *fakeAccount) CreateToken(_ context.Context, req api.TokenRequest) (api.NewToken, error) {
	f.request = req
	return api.NewToken{Info: api.TokenInfo{ID: "t1"}, Secret: "s3cret"}, f.call("token")
}
func (f *fakeAccount) RevokeToken(_ context.Context, id string) (api.Ended, error) {
	return api.Ended{}, f.call("revoke token %s", id)
}

type result struct {
	status      int
	out, errOut string
}

// signedIn saves one server and makes dial return f.
func signedIn(t *testing.T, f *fakeAccount) map[string]string {
	t.Helper()
	vars := map[string]string{"BONITO_HOME": t.TempDir()}
	err := config.Update(func(k string) string { return vars[k] }, func(c *config.Config) error {
		c.Set(config.Server{Name: "home", URL: "https://home", Token: "tok"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	old := dial
	t.Cleanup(func() { dial = old })
	dial = func(config.Server, string) api.Account { return f }
	return vars
}

func bonito(vars map[string]string, stdin string, args ...string) result {
	var out, errOut bytes.Buffer
	env := Env{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut, Getenv: func(k string) string { return vars[k] }}
	status := run(context.Background(), env, args)
	return result{status, out.String(), errOut.String()}
}

func drives(names ...string) []api.DriveInfo {
	var out []api.DriveInfo
	for i, n := range names {
		out = append(out, api.DriveInfo{ID: fmt.Sprintf("d%d", i+1), Name: n, Write: true})
	}
	return out
}

func TestOpenDrive(t *testing.T) {
	tests := []struct {
		name   string
		drives []api.DriveInfo
		ask    string
		opened string
		errHas string
	}{
		{name: "only drive", drives: drives("docs"), opened: "open d1"},
		{name: "by name", drives: drives("docs", "art"), ask: "art", opened: "open d2"},
		{name: "by id", drives: drives("docs", "art"), ask: "d2", opened: "open d2"},
		{name: "server and drive", drives: drives("docs", "art"), ask: "home/art", opened: "open d2"},
		{name: "several", drives: drives("docs", "art"), errHas: "docs, art. Add --drive"},
		{name: "none", errHas: "bonito drive create"},
		{name: "unknown", drives: drives("docs"), ask: "nope", errHas: "You have: docs"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeAccount{drives: tt.drives}
			vars := signedIn(t, f)
			_, err := OpenDrive(context.Background(), Env{Getenv: func(k string) string { return vars[k] }}, tt.ask)
			if tt.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errHas) {
					t.Fatalf("got %v, want %q", err, tt.errHas)
				}
				return
			}
			if err != nil || !slices.Equal(f.calls, []string{tt.opened}) {
				t.Fatalf("got %v %v", f.calls, err)
			}
		})
	}
}

func TestNotSignedInAndSession(t *testing.T) {
	r := bonito(map[string]string{"BONITO_HOME": t.TempDir()}, "", "drive")
	if r.status != 1 || !strings.Contains(r.errOut, "Not signed in to a server. Run bonito up to start one here, or bonito login URL.") {
		t.Fatalf("got %+v", r)
	}
	vars := signedIn(t, &fakeAccount{})
	var got []string
	dial = func(_ config.Server, s string) api.Account { got = append(got, s); return &fakeAccount{} }
	for _, k := range []string{"CODEX_THREAD_ID", "CODEX_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "BONITO_SESSION"} {
		vars[k] = k
		bonito(vars, "", "drive")
	}
	if want := []string{"CODEX_THREAD_ID", "CODEX_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "BONITO_SESSION"}; !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestCommands(t *testing.T) {
	people := []api.Membership{
		{User: api.User{ID: "u1", Name: "ann"}, Role: api.Owner},
		{User: api.User{ID: "u2", Name: "bo"}, Role: api.Editor},
		{User: api.User{ID: "u3", Name: "bo"}, Role: api.Viewer},
	}
	tests := []struct {
		args   string
		status int
		call   string // empty means nothing may be changed
		errHas string
	}{
		{args: "drive create art", call: "create art"},
		{args: "drive create --json art", call: "create art"},
		{args: "drive create", status: 2, errHas: "drive create NAME"},
		{args: "drive create a b", status: 2},
		{args: "drive rename docs paper", call: "rename d1 paper"},
		{args: "drive rename --server home docs paper", call: "rename d1 paper"},
		{args: "drive delete art --yes", call: "delete d2"},
		{args: "drive delete art", status: 1, errHas: "--yes"},
		{args: "drive delete home/ --yes", status: 2},
		{args: "drive delete art --server other/x --yes", status: 1},
		{args: "drive lst", status: 2},
		{args: "member set ann viewer --drive docs", call: "set d1 u1 viewer"},
		{args: "member set --drive=docs u2 owner", call: "set d1 u2 owner"},
		{args: "member set new editor --drive docs", call: "set d1 new editor"},
		{args: "member set bo viewer --drive docs", status: 1, errHas: "u2, u3"},
		{args: "member set ann boss --drive docs", status: 2, errHas: "owner, editor or viewer"},
		{args: "member set ann viewer", status: 1, errHas: "--drive"},
		{args: "member remove u3 --drive docs", call: "remove d1 u3"},
		{args: "member remove zed --drive docs", status: ExitNotFound, errHas: "Nobody"},
		{args: "invite revoke i1 --drive art", call: "revoke invite d2 i1"},
		{args: "token revoke t9", call: "revoke token t9"},
		{args: "token revoke -- -t9", call: "revoke token -t9"},
		{args: "token revoke t9 --nope", status: 2, errHas: "--help"},
		{args: "token create", status: 2, errHas: "--label"},
		{args: "token create --label x --kind device", status: 2},
		{args: "token create --label x --ttl -1h", status: 2},
		{args: "token create --label x --drive=", status: 2, errHas: "--drive is empty"},
		{args: "token create --label x --drive docs --folder=", status: 2},
		{args: "token create --label x --read-only", status: 1, errHas: "several drives"},
	}
	for _, tt := range tests {
		t.Run(tt.args, func(t *testing.T) {
			f := &fakeAccount{drives: drives("docs", "art"), members: people}
			r := bonito(signedIn(t, f), "", strings.Fields(tt.args)...)
			if r.status != tt.status || !strings.Contains(r.errOut, tt.errHas) {
				t.Errorf("got %+v", r)
			}
			var want []string
			if tt.call != "" {
				want = []string{tt.call}
			}
			if !slices.Equal(f.calls, want) {
				t.Errorf("calls %q, want %q", f.calls, want)
			}
		})
	}
}

func TestHelp(t *testing.T) {
	for _, args := range []string{"drive delete --help", "token create -h", "member set --help", "drive --help"} {
		f := &fakeAccount{}
		r := bonito(signedIn(t, f), "", strings.Fields(args)...)
		if r.status != 0 || !strings.HasPrefix(r.out, "usage: bonito ") || !strings.Contains(r.out, "--server") || r.errOut != "" {
			t.Errorf("%s: %+v", args, r)
		}
	}
}

func TestDeleteAsks(t *testing.T) {
	old := isTerminal
	t.Cleanup(func() { isTerminal = old })
	isTerminal = old
	for _, tt := range []struct {
		typed    string
		terminal bool
		deleted  bool
	}{
		{"docs\n", true, true},
		{"docs\r\n", true, true},
		{"doc\n", true, false},
		{"", true, false},
		{"docs\n", false, false},
	} {
		isTerminal = old
		if tt.terminal {
			isTerminal = func(io.Reader) bool { return true }
		}
		f := &fakeAccount{drives: drives("docs")}
		r := bonito(signedIn(t, f), tt.typed, "drive", "delete", "docs")
		if deleted := len(f.calls) == 1; deleted != tt.deleted || (r.status == 0) != tt.deleted {
			t.Errorf("%+v: %v %+v", tt, f.calls, r)
		}
	}
}

func TestTokenCreate(t *testing.T) {
	f := &fakeAccount{drives: drives("docs", "art")}
	vars := signedIn(t, f)
	r := bonito(vars, "", "token", "create", "--label", "ci", "--drive", "art", "--folder", "/in/box/", "--read-only", "--ttl", "90m")
	if r.status != 0 || r.out != "s3cret\n" || strings.Contains(r.errOut, "s3cret") || !strings.Contains(r.errOut, "art/in/box (read only)") {
		t.Fatalf("got %+v", r)
	}
	want := api.TokenRequest{Label: "ci", Kind: api.AgentToken, TTL: 90 * time.Minute, Grants: []api.Grant{{Drive: "d2", Folder: "in/box"}}}
	if fmt.Sprint(f.request) != fmt.Sprint(want) {
		t.Fatalf("asked for %+v", f.request)
	}
	r = bonito(vars, "", "token", "create", "--label", "box", "--kind", "sandbox")
	if r.status != 0 || f.request.TTL != time.Hour || f.request.Grants != nil {
		t.Fatalf("got %+v %+v", r, f.request)
	}
}

const evil = "a\x1b]0;x\x07\x1b[2J\u009b31m‮\nb\x7f\x9b"

func TestNothingReachesTheTerminal(t *testing.T) {
	past := time.Now().Add(-3 * time.Hour)
	f := &fakeAccount{
		drives:  []api.DriveInfo{{ID: evil, Name: evil, Prefix: evil}},
		members: []api.Membership{{User: api.User{ID: evil, Name: evil}, Role: api.Role(evil)}},
		invites: []api.Invite{{ID: evil, Role: api.Role(evil)}},
		tokens:  []api.TokenInfo{{ID: evil, Label: evil, Kind: api.TokenKind(evil), LastUsed: &past, Grants: []api.Grant{{Drive: evil, Folder: evil}}}},
	}
	vars := signedIn(t, f)
	check := func(args ...string) result {
		t.Helper()
		r := bonito(vars, "", args...)
		for _, s := range []string{r.out, r.errOut} {
			if i := strings.IndexFunc(s, func(c rune) bool { return c != '\n' && unsafeRune(c) }); i >= 0 || strings.Contains(s, "\x9b31") {
				t.Errorf("%v: %q", args, s)
			}
		}
		return r
	}
	for _, list := range []string{"drive list", "member list", "invite list", "token list"} {
		args := strings.Fields(list)
		if r := check(args...); r.status != 0 || strings.Count(r.out, "\n") != 2 {
			t.Errorf("%s: %+v", list, r)
		}
		var v []map[string]any
		if r := check(append(args, "--json")...); json.Unmarshal([]byte(r.out), &v) != nil || len(v) != 1 {
			t.Errorf("%s --json: %+v", list, r)
		}
	}
	check("token", "create", "--label", evil, "--drive", evil)
	check("member", "remove", evil, "--drive", evil)
	f.err = api.Errorf(api.CodeForbidden, "no %s", evil)
	if r := check("drive", "list"); r.status != ExitDenied || strings.Contains(r.errOut, "forbidden") {
		t.Errorf("got %+v", r)
	}
}

func TestEmptyListsAreJSONArrays(t *testing.T) {
	f := &fakeAccount{}
	vars := signedIn(t, f)
	for _, list := range []string{"drive list", "token list"} {
		if r := bonito(vars, "", append(strings.Fields(list), "--json")...); r.out != "[]\n" {
			t.Errorf("%s: %+v", list, r)
		}
	}
}

func TestAge(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-10 * time.Second: "just now", -5 * time.Minute: "5m ago", -3 * time.Hour: "3h ago",
		-72 * time.Hour: "3d ago", -90 * 24 * time.Hour: "3mo ago", -800 * 24 * time.Hour: "2y ago",
		time.Hour: "in 1h",
	} {
		if got := age(time.Now().Add(d)); got != want {
			t.Errorf("%v: got %q, want %q", d, got, want)
		}
	}
}

func (f *fakeAccount) Me(context.Context) (api.Me, error) { return api.Me{}, nil }
