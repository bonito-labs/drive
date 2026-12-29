package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/client"
)

type backend struct {
	mem *apitest.Mem

	mu     sync.Mutex
	grants map[string]apitest.Grant
	views  map[string]*counted
	calls  []string
	reads  []string // "offset+length" of every ReadBlock
	puts   int
}

// counted keeps one view per token, because a view remembers the blocks it was sent.
type counted struct {
	api.Drive
	b *backend
}

func (c *counted) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	c.b.mu.Lock()
	c.b.reads = append(c.b.reads, strconv.FormatInt(offset, 10)+"+"+strconv.FormatInt(length, 10))
	c.b.mu.Unlock()
	return c.Drive.ReadBlock(ctx, hash, offset, length)
}

func (c *counted) PutBlock(ctx context.Context, hash string, data []byte) error {
	c.b.mu.Lock()
	c.b.puts++
	c.b.mu.Unlock()
	return c.Drive.PutBlock(ctx, hash, data)
}

func newBackend() *backend {
	return &backend{mem: apitest.NewMem("test"), grants: map[string]apitest.Grant{}, views: map[string]*counted{}}
}

func (b *backend) token(g apitest.Grant) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	secret := "bon_" + strconv.Itoa(len(b.grants))
	b.grants[secret] = g
	return secret
}

func (b *backend) Account(secret, session string) (api.Account, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	g, ok := b.grants[secret]
	if !ok {
		return nil, api.Errorf(api.CodeUnauthorized, "That token does not work. Sign in again.")
	}
	if session != "" {
		g.Actor.Session = session
	}
	key := secret + "\x00" + session
	view := b.views[key]
	if view == nil {
		view = &counted{b.mem.Open(g), b}
		b.views[key] = view
	}
	return &account{b: b, grant: g, view: view}, nil
}

type account struct {
	b     *backend
	grant apitest.Grant
	view  api.Drive
}

func (a *account) called(parts ...string) error {
	a.b.mu.Lock()
	defer a.b.mu.Unlock()
	a.b.calls = append(a.b.calls, strings.Join(parts, " "))
	return nil
}

func (a *account) Me(context.Context) (api.Me, error) {
	return api.Me{User: api.User{ID: a.grant.Actor.User}}, nil
}

func (a *account) Drives(ctx context.Context) ([]api.DriveInfo, error) {
	info, err := a.view.Info(ctx)
	return []api.DriveInfo{info}, err
}

func (a *account) Open(_ context.Context, drive string) (api.Drive, error) {
	if drive != "drv_mem" && drive != "test" {
		return nil, api.Errorf(api.CodeNotFound, "There is no such drive.")
	}
	return a.view, nil
}

func (a *account) CreateDrive(_ context.Context, name string) (api.DriveInfo, error) {
	return api.DriveInfo{Name: name}, a.called("create", name)
}
func (a *account) RenameDrive(_ context.Context, d, name string) error {
	return a.called("rename", d, name)
}
func (a *account) DeleteDrive(_ context.Context, d string) error { return a.called("delete", d) }
func (a *account) Members(_ context.Context, d string) ([]api.Membership, error) {
	return []api.Membership{{Role: api.Owner}}, a.called("members", d)
}
func (a *account) SetMember(_ context.Context, d, u string, r api.Role) error {
	return a.called("set", d, u, string(r))
}
func (a *account) RemoveMember(_ context.Context, d, u string) error {
	return a.called("remove", d, u)
}
func (a *account) Invites(_ context.Context, d string) ([]api.Invite, error) {
	return nil, a.called("invites", d)
}
func (a *account) CreateInvite(_ context.Context, d string, r api.Role, ttl time.Duration) (api.Invite, error) {
	return api.Invite{ID: "inv", Role: r}, a.called("invite", d, ttl.String())
}
func (a *account) RevokeInvite(_ context.Context, d, i string) error { return a.called("revoke", d, i) }
func (a *account) Tokens(context.Context) ([]api.TokenInfo, error) {
	return []api.TokenInfo{{ID: "tok"}}, a.called("tokens")
}
func (a *account) CreateToken(_ context.Context, req api.TokenRequest) (api.NewToken, error) {
	return api.NewToken{Secret: "s", Info: api.TokenInfo{Label: req.Label}}, a.called("token", req.Label)
}
func (a *account) ExtendToken(_ context.Context, id string, ttl time.Duration) (api.TokenInfo, error) {
	return api.TokenInfo{ID: id}, a.called("extend", id, ttl.String())
}
func (a *account) RevokeToken(_ context.Context, id string) (api.Ended, error) {
	return api.Ended{Invites: 2, SignIns: 1, Links: 3}, a.called("untoken", id)
}

func (a *account) Users(context.Context) ([]api.User, error) { return nil, a.called("users") }

func (a *account) RemoveUser(_ context.Context, id string) error { return a.called("unuser", id) }

var owner = apitest.Grant{Actor: api.Actor{User: "usr_ada", Name: "Ada"}}

type rig struct {
	*testing.T
	b      *backend
	server *httptest.Server
	token  string
	drive  api.Drive
}

func setup(t *testing.T, wrap func(http.Handler) http.Handler) *rig {
	b := newBackend()
	h := newHandler(b)
	if wrap != nil {
		h = wrap(h)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	r := &rig{T: t, b: b, server: s, token: b.token(owner)}
	d, err := client.New(client.Config{URL: s.URL, Token: r.token}).Open(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	r.drive = d
	return r
}

func (r *rig) do(method, path string, body io.Reader, header ...string) (*http.Response, string) {
	r.Helper()
	req, err := http.NewRequest(method, r.server.URL+path, body)
	if err != nil {
		r.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	if method != "GET" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		r.Fatal(err)
	}
	return resp, string(data)
}

func (r *rig) upload(path string, data []byte) api.Entry {
	r.Helper()
	content, err := client.Upload(r.Context(), r.drive, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		r.Fatal(err)
	}
	result, err := r.drive.Commit(r.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: content}}})
	if err != nil {
		r.Fatal(err)
	}
	return result.Results[0].Entry
}

func random(n int) []byte {
	data := make([]byte, n)
	rand.Read(data)
	return data
}

func TestSuite(t *testing.T) {
	apitest.Run(t, apitest.GrantByPath, func(t *testing.T) apitest.Open {
		b := newBackend()
		s := httptest.NewServer(newHandler(b))
		t.Cleanup(s.Close)
		return func(t *testing.T, g apitest.Grant) api.Drive {
			d, err := client.New(client.Config{URL: s.URL, Token: b.token(g)}).Open(t.Context(), "test")
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
	})
}

func TestAccountRoutes(t *testing.T) {
	r := setup(t, nil)
	a := client.New(client.Config{URL: r.server.URL, Token: r.token})
	ctx := t.Context()
	me, err := a.Me(ctx)
	drives, err2 := a.Drives(ctx)
	made, err3 := a.CreateDrive(ctx, "n w")
	members, err4 := a.Members(ctx, "a/b")
	invite, err5 := a.CreateInvite(ctx, "d", api.Viewer, time.Hour)
	_, err6 := a.Invites(ctx, "d")
	tokens, err7 := a.Tokens(ctx)
	token, err8 := a.CreateToken(ctx, api.TokenRequest{Label: "l"})
	ended, err9 := a.RevokeToken(ctx, "t")
	for _, err := range []error{err, err2, err3, err4, err5, err6, err7, err8, err9,
		a.RenameDrive(ctx, "d", "e"), a.DeleteDrive(ctx, ".."), a.SetMember(ctx, "d", "u?#", api.Editor),
		a.RemoveMember(ctx, "d", "."), a.RevokeInvite(ctx, "d", "i%"), a.RemoveUser(ctx, "u")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if me.User.ID != "usr_ada" || len(drives) != 1 || made.Name != "n w" || len(members) != 1 || invite.Role != api.Viewer || len(tokens) != 1 || token.Info.Label != "l" || ended != (api.Ended{Invites: 2, SignIns: 1, Links: 3}) {
		t.Fatal(me, drives, made, members, invite, tokens, token, ended)
	}
	want := []string{"create n w", "members a/b", "invite d 1h0m0s", "invites d", "tokens", "token l", "untoken t",
		"rename d e", "delete ..", "set d u?# editor", "remove d .", "revoke d i%", "unuser u"}
	if !slices.Equal(r.b.calls, want) {
		t.Fatalf("%q", r.b.calls)
	}
}

func TestRefusals(t *testing.T) {
	r := setup(t, nil)
	for _, c := range []struct {
		method, path, body string
		header             []string
		status             int
		want               string
	}{
		{method: "GET", path: "/v1/me", header: []string{"Authorization", "nope"}, status: 401, want: `"unauthorized"`},
		{method: "GET", path: "/v1/me", header: []string{"Bonito-Session", strings.Repeat("s", 201)}, status: 400, want: "Bonito-Session"},
		{method: "GET", path: "/v1/me", header: []string{"Bonito-Session", "a\tb"}, status: 400, want: "Bonito-Session"},
		{method: "GET", path: "/v1/nothing", status: 404, want: `"not_found"`},
		{method: "DELETE", path: "/v1/me", status: 405, want: `"invalid"`},
		{method: "POST", path: "/v1/drives", body: `{"name":"a"} x`, status: 400, want: "after the JSON"},
		{method: "POST", path: "/v1/drives", body: `{`, status: 400, want: "not the JSON"},
		{method: "GET", path: "/v1/drives/test/changes?after=x", status: 400, want: "after must be"},
		{method: "GET", path: "/v1/drives/test/entries?recursive=maybe", status: 400, want: "recursive must be"},
		{method: "GET", path: "/v1/drives/gone/stat?path=a", status: 404, want: `"not_found"`},
	} {
		resp, body := r.do(c.method, c.path, strings.NewReader(c.body), c.header...)
		if resp.StatusCode != c.status || !strings.Contains(body, c.want) || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s: %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}
}

type spaces struct{}

func (spaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

func TestBodyLimits(t *testing.T) {
	r := setup(t, nil)
	for _, c := range []struct {
		method, path string
		limit        int64
	}{
		{"POST", "/v1/drives", 1 << 20},
		{"POST", "/v1/drives/test/blocks/missing", 20 << 20},
		{"POST", "/v1/drives/test/commits", 32 << 20},
		{"PUT", "/v1/drives/test/blocks/" + api.HashBlock(nil), api.BlockSize},
	} {
		over, body := r.do(c.method, c.path, io.LimitReader(spaces{}, c.limit+1))
		under, _ := r.do(c.method, c.path, io.LimitReader(spaces{}, c.limit))
		if over.StatusCode != 413 || !strings.Contains(body, `"too_large"`) || under.StatusCode == 413 {
			t.Errorf("%s: %d over the limit, %d at it", c.path, over.StatusCode, under.StatusCode)
		}
	}
}

func TestOneSpace(t *testing.T) {
	const text = "  \n{ \"a  \\\"  b\\\\\"  :\t\t[1,\r\n   2] ,\"\\\\  \":  \"  \" }   "
	want := " { \"a  \\\"  b\\\\\" :\t[1,\r2] ,\"\\\\  \": \"  \" } "
	for _, r := range []io.Reader{strings.NewReader(text), iotest.OneByteReader(strings.NewReader(text)), iotest.DataErrReader(strings.NewReader(text))} {
		if got, err := io.ReadAll(&oneSpace{r: r}); err != nil || string(got) != want {
			t.Errorf("%q %v", got, err)
		}
	}
}

func TestOddNames(t *testing.T) {
	r := setup(t, nil)
	for _, name := range []string{"100%/a%2Fb.txt", "what?.txt", "#1/.hidden", "a b/ c ", "héllo/日本.txt", `x;y&z=+\.txt`, "%2e%2e/f"} {
		var escaped []string
		for part := range strings.SplitSeq(name, "/") {
			escaped = append(escaped, url.PathEscape(part))
		}
		target := "/v1/drives/test/files/" + strings.Join(escaped, "/")
		resp, body := r.do("PUT", target, strings.NewReader(name))
		if resp.StatusCode != 200 {
			t.Fatalf("put %q: %s", name, body)
		}
		if resp, body = r.do("GET", target, nil); body != name {
			t.Errorf("get %q: %d %q", name, resp.StatusCode, body)
		}
		e, err := r.drive.Stat(t.Context(), name)
		if err != nil || e.Path != name {
			t.Errorf("stat %q: %q %v", name, e.Path, err)
		}
	}
}

func TestFileHeaders(t *testing.T) {
	r := setup(t, nil)
	for name, want := range map[string][2]string{
		"a.html": {"text/html; charset=utf-8", "inline"},
		"a.SVG":  {"image/svg+xml", "inline"},
		"a.js":   {"text/plain; charset=utf-8", "inline"},
		"a.png":  {"image/png", "inline"},
		"a.pdf":  {"application/pdf", "inline"},
		"a.exe":  {"application/octet-stream", "attachment"},
		"a":      {"application/octet-stream", "attachment"},
	} {
		e := r.upload(name, []byte("<script>alert(1)</script>"))
		for _, method := range []string{"GET", "HEAD"} {
			resp, _ := r.do(method, "/v1/drives/test/files/"+name, nil)
			h := resp.Header
			if h.Get("Content-Type") != want[0] || !strings.HasPrefix(h.Get("Content-Disposition"), want[1]) ||
				h.Get("X-Content-Type-Options") != "nosniff" ||
				name == "a.html" && !strings.HasPrefix(h.Get("Content-Security-Policy"), "sandbox;") ||
				h.Get("Cache-Control") != "private, no-cache" || h.Get("ETag") != `"`+e.CID+`"` || h.Get("Bonito-Id") != e.ID ||
				h.Get("Bonito-Rev") != strconv.FormatInt(e.Rev, 10) {
				t.Errorf("%s %s: %v", method, name, h)
			}
		}
	}
	old := r.upload("note.txt", []byte("x"))
	resp, _ := r.do("GET", "/v1/drives/test/files/note.txt?download=1&rev="+strconv.FormatInt(old.Rev, 10), nil)
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") || resp.Header.Get("Cache-Control") != "private, max-age=31536000, immutable" {
		t.Error("download of a revision:", resp.Header)
	}
	resp, _ = r.do("GET", "/v1/drives/test/files/a", nil, "Range", "bytes=900-")
	if resp.StatusCode != 416 || resp.Header.Get("Cache-Control") != "no-store" {
		t.Error(resp.Status, resp.Header)
	}
}

func TestPutKeepsTheExecBit(t *testing.T) {
	r := setup(t, nil)
	content := &api.Content{Size: 1, Inline: []byte("a")}
	made, err := r.drive.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "run.sh", Content: content, Exec: true}}})
	if err != nil {
		t.Fatal(err)
	}
	resp, body := r.do("PUT", "/v1/drives/test/files/run.sh?base="+strconv.FormatInt(made.Seq, 10), strings.NewReader("b"))
	if e, err := r.drive.Stat(t.Context(), "run.sh"); resp.StatusCode/100 != 2 || err != nil || !e.Exec || e.Rev == made.Seq {
		t.Fatal(resp.Status, body, e, err)
	}
}

func TestUndoRoute(t *testing.T) {
	r := setup(t, nil)
	first := r.upload("a.txt", []byte("one"))
	made, err := r.drive.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: first.ID, Base: first.Rev}}})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(dry string) {
		t.Helper()
		resp, body := r.do("POST", "/v1/drives/test/undo", strings.NewReader(fmt.Sprintf(`{"seqs":[%d],"dry_run":%s}`, made.Seq, dry)))
		if resp.StatusCode != 200 {
			t.Fatal(resp.Status, body)
		}
	}
	ask("true")
	if _, err := r.drive.Stat(t.Context(), "a.txt"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("a dry run changed the drive:", err)
	}
	ask("false")
	if e, err := r.drive.Stat(t.Context(), "a.txt"); err != nil || e.ID != first.ID {
		t.Fatal("not brought back:", e, err)
	}
	if resp, body := r.do("POST", "/v1/drives/test/undo", strings.NewReader(`{}`)); resp.StatusCode != 400 {
		t.Fatal("undo of nothing:", resp.Status, body)
	}
}

func TestFileRanges(t *testing.T) {
	r := setup(t, nil)
	data := random(2*api.BlockSize + 100)
	e := r.upload("big.bin", data)
	url := "/v1/drives/test/files/big.bin"
	ask := func(header string, from, to int, reads ...string) {
		t.Helper()
		r.b.reads = nil
		resp, body := r.do("GET", url, nil, "Range", header)
		if resp.StatusCode != 206 || body != string(data[from:to]) || !slices.Equal(r.b.reads, reads) {
			t.Errorf("%s: %s, %d bytes, reads %v", header, resp.Status, len(body), r.b.reads)
		}
	}
	bs := api.BlockSize
	ask("bytes="+strconv.Itoa(bs+10)+"-"+strconv.Itoa(bs+109), bs+10, bs+110, "10+100")
	ask("bytes="+strconv.Itoa(bs-5)+"-"+strconv.Itoa(bs+4), bs-5, bs+5, strconv.Itoa(bs-5)+"+5", "0+5")
	ask("bytes=-50", len(data)-50, len(data), "50+50")

	resp, body := r.do("GET", url, nil, "Range", "bytes=0-9,"+strconv.Itoa(2*bs)+"-"+strconv.Itoa(2*bs+9))
	if resp.StatusCode != 206 || !strings.Contains(body, string(data[:10])) || !strings.Contains(body, string(data[2*bs:2*bs+10])) {
		t.Error("two ranges:", resp.Status, len(body))
	}

	r.b.reads = nil
	if _, body := r.do("GET", url, nil); body != string(data) || len(r.b.reads) != 3 {
		t.Errorf("whole file: %d bytes, reads %v", len(body), r.b.reads)
	}
	r.b.reads = nil
	r.do("HEAD", url, nil)
	if resp, _ := r.do("GET", url, nil, "If-None-Match", `"`+e.CID+`"`); resp.StatusCode != 304 || len(r.b.reads) != 0 {
		t.Errorf("HEAD and a matching ETag: %s, reads %v", resp.Status, r.b.reads)
	}

	resp, body = r.do("PUT", url+"?base="+strconv.FormatInt(e.Rev, 10), strings.NewReader("new"))
	if resp.StatusCode != 200 {
		t.Fatal(body)
	}
	if _, body := r.do("GET", url+"?rev="+strconv.FormatInt(e.Rev, 10), nil); body != string(data) {
		t.Error("the earlier revision came back changed")
	}
	if resp, body := r.do("PUT", url, strings.NewReader("other")); resp.StatusCode != 409 || !strings.Contains(body, `"exists"`) {
		t.Error(resp.Status, body)
	}
}

func TestCutUploadIsNotCommitted(t *testing.T) {
	r := setup(t, nil)
	for _, size := range []int{1000, api.BlockSize + 1000} {
		req := httptest.NewRequest("PUT", "/v1/drives/test/files/cut", io.MultiReader(bytes.NewReader(random(size)), failing{}))
		req.Header.Set("Authorization", "Bearer "+r.token)
		w := httptest.NewRecorder()
		newHandler(r.b).ServeHTTP(w, req)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "cut off") {
			t.Errorf("%d: %s", w.Code, w.Body)
		}
	}
	if _, err := r.drive.Stat(t.Context(), "cut"); api.CodeOf(err) != api.CodeNotFound {
		t.Error("a cut upload was committed:", err)
	}
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestCommitAppliesOnceWhenTheReplyIsLost(t *testing.T) {
	var commits atomic.Int32
	var bodies sync.Map
	r := setup(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/commits") {
				next.ServeHTTP(w, r)
				return
			}
			data, _ := io.ReadAll(r.Body)
			bodies.Store(string(data), true)
			r.Body = io.NopCloser(bytes.NewReader(data))
			switch commits.Add(1) {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
			case 2:
				next.ServeHTTP(httptest.NewRecorder(), r)
				panic(http.ErrAbortHandler)
			case 3:
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", "100")
				w.Write([]byte(`{"seq":`))
				panic(http.ErrAbortHandler)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	result, err := r.drive.Commit(t.Context(), api.CommitRequest{Key: "once", Ops: []api.Op{{Kind: api.OpPut, Path: "a", Content: &api.Content{Size: 1, Inline: []byte("x")}}}})
	if err != nil {
		t.Fatal(err)
	}
	info, _ := r.drive.Info(t.Context())
	distinct := 0
	bodies.Range(func(any, any) bool { distinct++; return true })
	if result.Seq != 1 || info.Seq != 1 || commits.Load() != 4 || distinct != 1 {
		t.Fatalf("seq %d, drive at %d, %d tries, %d bodies", result.Seq, info.Seq, commits.Load(), distinct)
	}
}

func TestDamagedBlock(t *testing.T) {
	var cut atomic.Bool
	r := setup(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || !strings.Contains(r.URL.Path, "/blocks/") {
				next.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			data := rec.Body.Bytes()
			if cut.Load() {
				data = data[:len(data)-1]
			} else {
				data[len(data)/2] ^= 1
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(data)
		})
	})
	e := r.upload("big", random(api.BlockSize+100))
	m, err := r.drive.Manifest(t.Context(), e.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, short := range []bool{false, true} {
		cut.Store(short)
		body, err := r.drive.ReadBlock(t.Context(), m.Blocks[0], 0, -1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(body); err == nil {
			t.Error("ReadBlock accepted it, cut", short)
		}
		body.Close()
		file, err := os.Create(filepath.Join(t.TempDir(), "f"))
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Download(t.Context(), r.drive, m, file); err == nil {
			t.Error("Download accepted it, cut", short)
		}
		file.Close()
		if _, err := client.NewReader(t.Context(), r.drive, m).ReadAt(make([]byte, m.Entry.Size), 0); err == nil {
			t.Error("ReadAt accepted it, cut", short)
		}
		n, err := io.Copy(io.Discard, client.NewReader(t.Context(), r.drive, m))
		if err == nil || n >= api.BlockSize {
			t.Errorf("Read gave %d bytes and %v, cut %v", n, err, short)
		}
	}
}

func TestUploadAndDownload(t *testing.T) {
	r := setup(t, nil)
	data := random(8*api.BlockSize + 5)
	copy(data[api.BlockSize:2*api.BlockSize], data[:api.BlockSize])
	e := r.upload("big", data)
	if r.b.puts != 8 {
		t.Errorf("sent %d blocks, want 8", r.b.puts)
	}
	if _, err := client.Upload(t.Context(), r.drive, bytes.NewReader(data), int64(len(data))); err != nil || r.b.puts != 8 {
		t.Errorf("sent again: %d blocks, %v", r.b.puts, err)
	}
	m, err := r.drive.Manifest(t.Context(), e.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := client.Download(t.Context(), r.drive, m, file); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file.Name()); !bytes.Equal(got, data) {
		t.Error("download differs")
	}
	reader := client.NewReader(t.Context(), r.drive, m)
	defer reader.Close()
	r.b.reads = nil
	got, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(got, data) || len(r.b.reads) != 9 {
		t.Errorf("read all: %d bytes, %d requests, %v", len(got), len(r.b.reads), err)
	}
	part := make([]byte, 20)
	if _, err := reader.ReadAt(part, api.BlockSize-10); err != nil || !bytes.Equal(part, data[api.BlockSize-10:api.BlockSize+10]) {
		t.Error("ReadAt across blocks:", err)
	}

	if _, err := client.Upload(t.Context(), r.drive, &shifting{data: random(api.BlockSize)}, api.BlockSize); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Error("a changing file:", err)
	}
	if _, err := client.Upload(t.Context(), r.drive, bytes.NewReader(data[:10]), api.BlockSize); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Error("a shrunk file:", err)
	}
}

// shifting is different every time it is read.
type shifting struct{ data []byte }

func (s *shifting) ReadAt(p []byte, off int64) (int, error) {
	s.data[off]++
	return copy(p, s.data[off:]), nil
}

func TestEventsEndWithTheClient(t *testing.T) {
	ended := make(chan struct{})
	r := setup(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r)
			if strings.HasSuffix(r.URL.Path, "/events") {
				close(ended)
			}
		})
	})
	r.upload("a", []byte("x"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", r.server.URL+"/v1/drives/test/events?after=9", nil)
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Last-Event-ID", "0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	want := ": connected\n\nid: 1\nevent: seq\ndata: {\"seq\":1}\n\n"
	got := make([]byte, len(want))
	if _, err := io.ReadFull(resp.Body, got); err != nil || string(got) != want {
		t.Fatalf("%q %v", got, err)
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler is still running")
	}
}

func TestSlowLargeCommitsLeaveRoomForOthers(t *testing.T) {
	r := setup(t, nil)
	for range largeCommits {
		conn, err := net.Dial("tcp", r.server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprintf(conn, "POST /v1/drives/test/commits HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n{", r.token, maxCommit)
	}
	time.Sleep(200 * time.Millisecond) // all of them are waiting or being read
	done := make(chan api.Entry, 1)
	go func() { done <- r.upload("small.txt", []byte("x")) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a small commit waits for the large ones")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	someone := owner
	someone.Actor.User = "usr_other"
	other, err := client.New(client.Config{URL: r.server.URL, Token: r.b.token(someone)}).Open(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	ops := make([]api.Op, 5)
	for i := range ops {
		ops[i] = api.Op{Kind: api.OpPut, Path: fmt.Sprint(i), Content: &api.Content{Size: api.MaxInline, Inline: random(api.MaxInline)}}
	}
	if _, err := other.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
		t.Fatal("a large commit of someone else waits for them too:", err)
	}
}

func TestHeadOfEvents(t *testing.T) {
	r := setup(t, nil)
	resp, _ := r.do("HEAD", "/v1/drives/test/events", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(resp.Status, resp.Header)
	}
}

// One person cannot take every place for large commits by sending odd cookies along.
func TestLargeCommitPlacesAreByPerson(t *testing.T) {
	r := setup(t, nil)
	address := strings.TrimPrefix(r.server.URL, "http://")
	for i := range largeCommits + 2 {
		c, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "POST /v1/drives/test/commits HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nCookie: bonito_session=z%d\r\nContent-Type: application/json\r\nContent-Length: 1000000\r\n\r\n{\"key\":\"", address, r.token, i)
	}
	time.Sleep(200 * time.Millisecond)
	other := owner
	other.Actor.User = "usr_other"
	d, err := client.New(client.Config{URL: r.server.URL, Token: r.b.token(other)}).Open(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := api.CommitRequest{Key: api.NewKey()}
	for i := range 6 {
		req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: fmt.Sprint("f", i), Content: &api.Content{Size: 60 << 10, Inline: random(60 << 10)}})
	}
	if _, err := d.Commit(ctx, req); err != nil {
		t.Fatal(err)
	}
}

func TestCommitBody(t *testing.T) {
	read := func(text string) (commitBody, error) {
		var c commitBody
		return c, c.read(json.NewDecoder(strings.NewReader(text)))
	}
	text := `{"key":"k","ops":[{"kind":"mkdir","path":"a"},{"kind":"put","path":"b","content":{"size":1,"inline":"YQ=="}}],"message":"m","session":"s","reads":[{"id":"e","rev":3}],"undoes":[4],"deletes":"hold"}`
	var want api.CommitRequest
	if err := json.Unmarshal([]byte(text), &want); err != nil {
		t.Fatal(err)
	}
	got, err := read(text)
	if err != nil || !reflect.DeepEqual(got.CommitRequest, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, bad := range []string{``, `null`, `[]`, `{`, `{"ops":3}`, `{"ops":[3]}`, `{"ops":[`, `{"ops":[{}`, `{"key":3}`, `{"key"}`} {
		if _, err := read(bad); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
	for _, name := range []string{"ops", "OPS", "opſ"} {
		if _, err := read(`{"` + name + `":[` + strings.Repeat("{},", api.MaxOps) + `{}]}`); err == nil {
			t.Errorf("%s holds more than %d operations", name, api.MaxOps)
		}
	}
}
