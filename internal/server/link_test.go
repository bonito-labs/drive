package server

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/client"
)

type linking struct {
	t      *testing.T
	server *Server
	url    string
	owner  string // its token
	drive  api.Drive
}

func newLinking(t *testing.T) *linking {
	s, url := start(t)
	s.SetPlace(Place{URL: url})
	owner, err := s.Store.Setup(t.Context(), "Boss", "setup")
	if err != nil {
		t.Fatal(err)
	}
	boss := client.New(client.Config{URL: url, Token: owner.Secret})
	info, err := boss.CreateDrive(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	drive, err := boss.Open(t.Context(), info.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &linking{t, s, url, owner.Secret, drive}
}

func (l *linking) put(path string, data []byte) api.Entry {
	l.t.Helper()
	content, err := api.Upload(l.t.Context(), l.drive, bytes.NewReader(data))
	if err != nil {
		l.t.Fatal(err)
	}
	r, err := l.drive.Commit(l.t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: content}}})
	if err != nil {
		l.t.Fatal(err)
	}
	return r.Results[0].Entry
}

func (l *linking) link(req api.LinkRequest) api.Link {
	l.t.Helper()
	made, err := l.drive.(api.Links).CreateLink(l.t.Context(), req)
	if err != nil {
		l.t.Fatal(err)
	}
	return made
}

// fetch asks as a program that has only the address.
func fetch(t *testing.T, method, url string, header ...string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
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

func TestLinksOverHTTP(t *testing.T) {
	apitest.RunLinks(t, func(t *testing.T) apitest.Open {
		s, url := start(t)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		owner, err := s.Store.Setup(t.Context(), "Boss", "setup")
		must(err)
		boss := client.New(client.Config{URL: url, Token: owner.Secret})
		drive, err := boss.CreateDrive(t.Context(), "test")
		must(err)
		known := map[string]bool{}
		return func(t *testing.T, g apitest.Grant) api.Drive {
			if !known[g.Actor.User] {
				known[g.Actor.User] = true
				_, err := s.Store.AddUser(t.Context(), api.User{ID: g.Actor.User, Name: g.Actor.Name})
				must(err)
				must(boss.SetMember(t.Context(), drive.ID, g.Actor.User, api.Editor))
			}
			req := api.TokenRequest{Label: g.Actor.Label, Kind: g.Actor.Kind}
			if req.Kind == "" {
				req.Kind = api.DeviceToken
			}
			if g.Prefix != "" || g.ReadOnly {
				req.Grants = []api.Grant{{Drive: drive.ID, Folder: g.Prefix, Write: !g.ReadOnly}}
			}
			token, err := s.Store.Issue(t.Context(), g.Actor.User, req)
			must(err)
			d, err := client.New(client.Config{URL: url, Token: token.Secret}).Open(t.Context(), drive.ID)
			must(err)
			return d
		}
	})
}

func TestFollowingALink(t *testing.T) {
	l := newLinking(t)
	data := random(api.BlockSize + 1000)
	e := l.put("videos/clip.mp4", data)
	made := l.link(api.LinkRequest{Path: e.Path})

	resp, body := fetch(t, "GET", made.URL)
	h := resp.Header
	if resp.StatusCode != 200 || !bytes.Equal(body, data) || h.Get("Content-Type") != "video/mp4" || h.Get("Cache-Control") != "private, no-store" ||
		h.Get("Referrer-Policy") != "no-referrer" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Access-Control-Allow-Origin") != "" || h.Get("Set-Cookie") != "" {
		t.Fatalf("%d %d bytes %v", resp.StatusCode, len(body), h)
	}
	etag := h.Get("ETag")
	resp, body = fetch(t, "HEAD", made.URL)
	if resp.StatusCode != 200 || len(body) != 0 || resp.ContentLength != int64(len(data)) || resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("head: %d %d %v", resp.StatusCode, resp.ContentLength, resp.Header)
	}
	from := api.BlockSize - 10
	for _, c := range []struct {
		header []string
		status int
		want   []byte
	}{
		{[]string{"Range", "bytes=4194294-4194313"}, 206, data[from : from+20]},
		{[]string{"Range", "bytes=-7"}, 206, data[len(data)-7:]},
		{[]string{"Range", "bytes=0-3", "If-Range", etag}, 206, data[:4]},
		{[]string{"Range", "bytes=0-3", "If-Range", `"other"`}, 200, data},
		{[]string{"If-None-Match", etag}, 304, nil},
	} {
		resp, body := fetch(t, "GET", made.URL, c.header...)
		if resp.StatusCode != c.status || !bytes.Equal(body, c.want) {
			t.Errorf("%v: %d with %d bytes", c.header, resp.StatusCode, len(body))
		}
	}
	resp, _ = fetch(t, "GET", made.URL, "Range", "bytes=999999999-")
	if resp.StatusCode != 416 || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("a range past the end: %d %v", resp.StatusCode, resp.Header)
	}
	if resp, _ = fetch(t, "POST", made.URL); resp.StatusCode != 405 {
		t.Errorf("post: %d", resp.StatusCode)
	}

	fixed := l.link(api.LinkRequest{ID: e.ID, Rev: e.Rev})
	if resp, _ = fetch(t, "HEAD", fixed.URL); resp.Header.Get("Cache-Control") != "private, no-cache" {
		t.Errorf("fixed: %v", resp.Header)
	}
}

func TestLinkNames(t *testing.T) {
	l := newLinking(t)
	for _, name := range []string{"a b.txt", "héllo 日本.csv", "100%.txt", "a%2Fb.txt", "what?#1.txt", "..hidden..", "it's;x&y=+.txt"} {
		e := l.put("odd/"+name, []byte(name))
		made := l.link(api.LinkRequest{ID: e.ID})
		if strings.ContainsAny(made.URL, " ?#'\"") {
			t.Errorf("%q has the address %s", name, made.URL)
		}
		resp, body := fetch(t, "GET", made.URL)
		if resp.StatusCode != 200 || string(body) != name {
			t.Errorf("%q: %d %q from %s", name, resp.StatusCode, body, made.URL)
		}
		// The secret alone decides what is given.
		short := made.URL[:strings.LastIndexByte(made.URL, '/')]
		for _, other := range []string{"/x.mp4", "/a%2F..%2Fb", "/deeper/name", "/", "/%2E%2E"} {
			if resp, body := fetch(t, "GET", short+other); resp.StatusCode != 200 || string(body) != name {
				t.Errorf("%q as %s: %d %q", name, other, resp.StatusCode, body)
			}
		}
	}
}

func TestDeadLinks(t *testing.T) {
	logged := &safeBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	l := newLinking(t)
	e := l.put("before.txt", []byte("x"))
	big := random(8 * api.BlockSize)
	l.put("big.bin", big)

	made := l.link(api.LinkRequest{ID: e.ID})
	if _, err := l.drive.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "after-secret-name.txt"}}}); err != nil {
		t.Fatal(err)
	}
	resp, _ := fetch(t, "GET", made.URL)
	if d := resp.Header.Get("Content-Disposition"); resp.StatusCode != 200 || !strings.Contains(d, "before.txt") || strings.Contains(d, "after") {
		t.Fatalf("after a rename: %d %s", resp.StatusCode, d)
	}
	if err := l.drive.(api.Links).RevokeLink(t.Context(), made.ID); err != nil {
		t.Fatal(err)
	}
	gone, goneBody := fetch(t, "GET", made.URL)
	unknown, unknownBody := fetch(t, "GET", l.url+"/l/nothing/before.txt")
	if gone.StatusCode != 404 || unknown.StatusCode != 404 || !bytes.Equal(goneBody, unknownBody) || gone.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q and %d %q", gone.StatusCode, goneBody, unknown.StatusCode, unknownBody)
	}

	long := l.link(api.LinkRequest{Path: "big.bin"})
	stream, err := http.Get(long.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if _, err := io.ReadFull(stream.Body, make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	if err := l.drive.(api.Links).RevokeLink(t.Context(), long.ID); err != nil {
		t.Fatal(err)
	}
	rest, err := io.Copy(io.Discard, stream.Body)
	if err == nil || rest+1000 >= int64(len(big)) {
		t.Fatalf("the download went on after the link was revoked: %d more bytes, %v", rest, err)
	}

	for _, link := range []api.Link{made, long} {
		_, rest, _ := strings.Cut(link.URL, "/l/")
		secret, _, _ := strings.Cut(rest, "/")
		if strings.Contains(logged.String(), secret) {
			t.Fatalf("the log has a secret:\n%s", logged)
		}
	}
}

func TestLinkSaysWhoseCertificate(t *testing.T) {
	l := newLinking(t)
	e := l.put("a.txt", []byte("x"))
	if made := l.link(api.LinkRequest{ID: e.ID}); made.Fingerprint != "" || !strings.HasPrefix(made.URL, l.url+"/l/") {
		t.Fatalf("%+v", made)
	}
	l.server.SetPlace(Place{URL: "https://10.0.0.1:7443/", Fingerprint: "abc"})
	if made := l.link(api.LinkRequest{ID: e.ID}); made.Fingerprint != "abc" || !strings.HasPrefix(made.URL, "https://10.0.0.1:7443/l/") {
		t.Fatalf("%+v", made)
	}
}
