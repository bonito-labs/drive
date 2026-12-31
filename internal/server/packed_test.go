package server

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

type packedRig struct {
	s     *Server
	url   string
	token string
	drive string // address of the drive
	id    string
}

// packedDrive has 300 files in docs and 300 in the trash. Some have names that
// are hard to keep whole.
func packedDrive(t *testing.T) packedRig {
	t.Helper()
	s, url := start(t)
	owner, err := s.Store.Setup(t.Context(), "Ada", "setup")
	if err != nil {
		t.Fatal(err)
	}
	boss := client.New(client.Config{URL: url, Token: owner.Secret})
	info, err := boss.CreateDrive(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	d, err := boss.Open(t.Context(), info.ID)
	if err != nil {
		t.Fatal(err)
	}
	var put, remove []api.Op
	for i := range 300 {
		name := fmt.Sprintf("report %03d.md", i)
		if i%50 == 0 {
			name = fmt.Sprintf("Ünï 日本 🐟 <&> \"%03d\"", i)
		}
		for _, folder := range []string{"docs/", "old/"} {
			put = append(put, api.Op{Kind: api.OpPut, Path: folder + name, Content: &api.Content{Size: 1, Inline: []byte("x")}})
		}
	}
	if _, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Message: "import", Ops: put}); err != nil {
		t.Fatal(err)
	}
	page, err := d.List(t.Context(), api.ListOptions{Folder: "old", Limit: 1000})
	if err != nil || len(page.Entries) != 300 {
		t.Fatal(len(page.Entries), err)
	}
	for _, e := range page.Entries {
		remove = append(remove, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
	}
	if _, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: remove}); err != nil {
		t.Fatal(err)
	}
	return packedRig{s, url, owner.Secret, "/v1/drives/" + info.ID, info.ID}
}

// ask sends a request as it is, without net/http adding or undoing a compression.
func (p packedRig) ask(t *testing.T, method, path string, headers ...string) (*http.Response, []byte) {
	t.Helper()
	r, _ := http.NewRequest(method, p.url+path, nil)
	r.Header.Set("Authorization", "Bearer "+p.token)
	for i := 0; i < len(headers); i += 2 {
		if headers[i] == "Host" {
			r.Host = headers[i+1]
		} else {
			r.Header.Add(headers[i], headers[i+1])
		}
	}
	resp, err := (&http.Transport{DisableCompression: true, DisableKeepAlives: true}).RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

func isPacked(resp *http.Response) bool { return resp.Header.Get("Content-Encoding") == "gzip" }

func TestListsArePackedForOtherComputers(t *testing.T) {
	p := packedDrive(t)
	for _, path := range []string{"/entries?folder=docs", "/entries?recursive=true&limit=1000", "/entries?deleted=true", "/changes?after=0", "/history"} {
		plain, want := p.ask(t, "GET", p.drive+path, "X-Forwarded-For", "203.0.113.9")
		packed, got := p.ask(t, "GET", p.drive+path, "X-Forwarded-For", "203.0.113.9", "Accept-Encoding", "gzip, deflate, br")
		if isPacked(plain) || !isPacked(packed) {
			t.Fatalf("%s: packed %v without asking and %v when asked", path, isPacked(plain), isPacked(packed))
		}
		if len(got)*4 > len(want) || packed.ContentLength != int64(len(got)) {
			t.Errorf("%s: %d bytes instead of %d, with length %d", path, len(got), len(want), packed.ContentLength)
		}
		for _, resp := range []*http.Response{plain, packed} {
			if resp.Header.Get("Vary") != "Accept-Encoding" || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("%s: %v", path, resp.Header)
			}
		}
		z, err := gzip.NewReader(bytes.NewReader(got))
		if err != nil {
			t.Fatal(err)
		}
		if back, err := io.ReadAll(z); err != nil || !bytes.Equal(back, want) {
			t.Errorf("%s: another answer when packed (%v)", path, err)
		}
	}
}

func TestWhoGetsPackedLists(t *testing.T) {
	p := packedDrive(t)
	list := p.drive + "/entries?folder=docs"
	for _, c := range []struct {
		headers []string
		want    bool
	}{
		{nil, false}, // from this computer
		{[]string{"Host", "localhost:7420"}, false},
		{[]string{"Host", "[::1]:7420"}, false},
		{[]string{"X-Forwarded-For", "203.0.113.9"}, true},
		{[]string{"X-Forwarded-Proto", "https"}, true},
		{[]string{"Forwarded", "for=203.0.113.9"}, true},
		{[]string{"Via", "1.1 proxy"}, true},
		{[]string{"Host", "drive.example.com"}, true}, // a proxy or tunnel that says nothing else
	} {
		if resp, _ := p.ask(t, "GET", list, append(c.headers, "Accept-Encoding", "gzip")...); isPacked(resp) != c.want {
			t.Errorf("%q: packed %v", c.headers, !c.want)
		}
	}
	p.s.behindProxy.Store(true)
	for accept, want := range map[string]bool{
		"gzip": true, "br, GZIP;q=0.5": true, "gzip;q=0": false, "gzip; q=0.0, br": false, "identity": false, "br": false, "": false,
	} {
		if resp, _ := p.ask(t, "GET", list, "Accept-Encoding", accept); isPacked(resp) != want {
			t.Errorf("Accept-Encoding %q: packed %v", accept, !want)
		}
	}
	head, body := p.ask(t, "HEAD", list, "Accept-Encoding", "gzip")
	if get, sent := p.ask(t, "GET", list, "Accept-Encoding", "gzip"); !isPacked(head) || len(body) != 0 || head.ContentLength != get.ContentLength || int(get.ContentLength) != len(sent) {
		t.Errorf("HEAD says %d and GET %d", head.ContentLength, get.ContentLength)
	}
	if resp, body := p.ask(t, "GET", p.drive+"/entries?folder=docs&limit=2", "Accept-Encoding", "gzip"); isPacked(resp) || !bytes.HasPrefix(body, []byte("{")) {
		t.Error("a small answer was packed")
	}
	long := strings.Repeat("x", 3000)
	if resp, body := p.ask(t, "GET", p.drive+"/entries?as_of="+long, "Accept-Encoding", "gzip"); resp.StatusCode != http.StatusBadRequest || isPacked(resp) || !bytes.HasPrefix(body, []byte(`{"error"`)) {
		t.Errorf("refusal: %d %v %.40s", resp.StatusCode, isPacked(resp), body)
	}
}

// The size of a compressed reply hints at what is in it, so whatever can hold a
// secret stays as it is, also when it is long.
func TestSecretsAreNeverPacked(t *testing.T) {
	p := packedDrive(t)
	p.s.behindProxy.Store(true)
	boss := client.New(client.Config{URL: p.url, Token: p.token})
	for i := range 40 {
		if _, err := boss.CreateToken(t.Context(), api.TokenRequest{Label: fmt.Sprint("laptop ", i), Kind: api.DeviceToken}); err != nil {
			t.Fatal(err)
		}
		if _, err := boss.CreateInvite(t.Context(), p.id, api.Editor, 0); err != nil {
			t.Fatal(err)
		}
	}
	long := 0
	for _, path := range []string{"/v1/me", "/v1/tokens", "/v1/users", "/v1/drives", p.drive, p.drive + "/invites", p.drive + "/members", p.drive + "/links", p.drive + "/live", p.drive + "/rules", p.drive + "/holds", p.drive + "/drafts"} {
		resp, body := p.ask(t, "GET", path, "Accept-Encoding", "gzip")
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "" || body[0] != '{' {
			t.Errorf("%s: %d with %q", path, resp.StatusCode, resp.Header.Get("Content-Encoding"))
		}
		if len(body) >= packFrom {
			long++
		}
	}
	if long < 2 {
		t.Errorf("only %d of these were long enough to pack", long)
	}
}

// cutting passes on all but the end of the next answer to a list.
type cutting struct {
	target string
	after  atomic.Int64 // bytes of the body; negative passes everything
	cuts   atomic.Int64
	once   bool
}

func (c *cutting) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.URL.Scheme, r.URL.Host, r.RequestURI = "http", strings.TrimPrefix(c.target, "http://"), ""
	resp, err := (&http.Transport{DisableCompression: true, DisableKeepAlives: true}).RoundTrip(r)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	for name, v := range resp.Header {
		w.Header()[name] = v
	}
	w.WriteHeader(resp.StatusCode)
	after := c.after.Load()
	if after < 0 || !strings.HasSuffix(r.URL.Path, "/entries") {
		w.Write(body)
		return
	}
	c.cuts.Add(1)
	if c.once {
		c.after.Store(-1)
	}
	w.Write(body[:min(int(after), len(body)-1)])
	http.NewResponseController(w).Flush()
	panic(http.ErrAbortHandler)
}

func TestCutPackedListIsNeverShort(t *testing.T) {
	p := packedDrive(t)
	p.s.behindProxy.Store(true)
	_, whole := p.ask(t, "GET", p.drive+"/entries?folder=docs&limit=1000", "Accept-Encoding", "gzip")
	c := &cutting{target: p.url}
	c.after.Store(-1)
	link := httptest.NewServer(c)
	defer link.Close()
	open := func(patience time.Duration) api.Drive {
		d, err := client.New(client.Config{URL: link.URL, Token: p.token, Patience: patience}).Open(t.Context(), p.id)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	docs := api.ListOptions{Folder: "docs", Limit: 1000}
	d := open(-1)
	for _, after := range []int{0, 1, 9, 10, 11, len(whole) / 2, len(whole) - 9, len(whole) - 8, len(whole) - 1} {
		c.after.Store(int64(after))
		page, err := d.List(t.Context(), docs)
		if api.CodeOf(err) != api.CodeUnavailable || len(page.Entries) != 0 {
			t.Errorf("cut after %d of %d bytes: %d entries, %v", after, len(whole), len(page.Entries), err)
		}
	}
	c.once = true
	c.after.Store(int64(len(whole) / 2))
	before := c.cuts.Load()
	if page, err := open(0).List(t.Context(), docs); err != nil || len(page.Entries) != 300 || c.cuts.Load() != before+1 {
		t.Errorf("after one cut: %d entries, %v", len(page.Entries), err)
	}
}
