package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

// grepWire notes the searches that pass between the commands and a real server.
type grepWire struct {
	limits []int // asked for, one per request
	sizes  []int // matches in each reply that has any
	counts int   // files counted in all replies
	after  func(requests int)
	old    bool // the server does not know Count
}

func wireGrep(d *desk) *grepWire {
	d.t.Helper()
	w := &grepWire{}
	target, err := url.Parse(d.url)
	if err != nil {
		d.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/grep") {
			proxy.ServeHTTP(rw, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		var opt api.GrepOptions
		if err != nil || json.Unmarshal(body, &opt) != nil {
			d.t.Errorf("not a search: %q %v", body, err)
		}
		if w.old {
			opt.Count = false
			body, _ = json.Marshal(opt)
			r.ContentLength = int64(len(body))
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.Header.Del("Accept-Encoding")
		reply := httptest.NewRecorder()
		proxy.ServeHTTP(reply, r)
		var page api.GrepPage
		if err := json.Unmarshal(reply.Body.Bytes(), &page); err != nil {
			d.t.Errorf("not a page: %v", err)
		}
		w.limits = append(w.limits, opt.Limit)
		if len(page.Matches) > 0 {
			w.sizes = append(w.sizes, len(page.Matches))
		}
		w.counts += len(page.Counts)
		if w.after != nil {
			w.after(len(w.limits))
		}
		rw.Header().Set("Content-Type", reply.Header().Get("Content-Type"))
		rw.WriteHeader(reply.Code)
		_, _ = rw.Write(reply.Body.Bytes())
	}))
	d.t.Cleanup(front.Close)
	if err := config.Update(d.getenv, func(c *config.Config) error {
		s, _, err := c.Pick("")
		s.URL = front.URL
		c.Set(s)
		return err
	}); err != nil {
		d.t.Fatal(err)
	}
	return w
}

func numbered(path string, lines int) (text, printed string) {
	var a, b strings.Builder
	for i := range lines {
		fmt.Fprintf(&a, "k%d\n", i+1)
		fmt.Fprintf(&b, "%s:%d:k%d\n", path, i+1, i+1)
	}
	return a.String(), b.String()
}

func TestGrepPagesOnTheWire(t *testing.T) {
	d := newDesk(t)
	text, printed := numbered("one/big.txt", 2350)
	d.at("team", "one/big.txt", text)
	first, firstPrinted := numbered("two/a.txt", 700)
	second, secondPrinted := numbered("two/b.txt", 700)
	d.at("team", "two/a.txt", first)
	d.at("team", "two/b.txt", second)
	top := func(n int) string { return strings.Join(strings.SplitAfter(printed, "\n")[:n], "") }

	for _, c := range []struct {
		args        []string
		out         string
		first, rest int
		sizes       []int // nil where a slow server may cut a page between files
	}{
		{[]string{"k", "one"}, printed, 0, api.MaxPage, []int{100, 1000, 1000, 250}},
		{[]string{"k", "one/big.txt"}, printed, 0, api.MaxPage, []int{100, 1000, 1000, 250}},
		{[]string{"-c", "-C", "3", "k", "one"}, "one/big.txt:2350\n", 0, 0, []int{}},
		{[]string{"-c", "(k)", "one"}, "one/big.txt:2350\n", 0, api.MaxPage, []int{100, 1000, 1000, 250}},
		{[]string{"k", "two"}, firstPrinted + secondPrinted, 0, api.MaxPage, nil},
		{[]string{"-C", "1", "k[0-9]*[05]$", "one"}, "", 0, 0, []int{100, 100, 100, 100, 70}},
		{[]string{"--limit", "5", "k", "one"}, top(5), 5, 5, []int{5}},
		{[]string{"--limit", "1200", "k", "one"}, top(1200), 1000, 200, []int{1000, 200}},
		{[]string{"--limit", "120", "k", "one/big.txt"}, top(120), 0, api.MaxPage, []int{100, 1000}},
	} {
		w := wireGrep(d)
		got := d.ok(append([]string{"grep"}, c.args...)...)
		if c.out != "" && got.out != c.out || got.errOut != "" {
			t.Errorf("%q printed %d lines, want %d (%s)", c.args, strings.Count(got.out, "\n"), strings.Count(c.out, "\n"), got.errOut)
		}
		if w.limits[0] != c.first || slices.ContainsFunc(w.limits[1:], func(n int) bool { return n != c.rest }) {
			t.Errorf("%q asked for %v, want %d and then %d", c.args, w.limits, c.first, c.rest)
		}
		if c.sizes != nil && !slices.Equal(w.sizes, c.sizes) {
			t.Errorf("%q got pages of %v, want %v", c.args, w.sizes, c.sizes)
		}
	}
}

func TestGrepTotalsOnTheWire(t *testing.T) {
	d := newDesk(t)
	for _, path := range []string{"a/x.txt", "a-b.txt", "z/é \u4f60.txt"} {
		text, _ := numbered(path, 1500)
		d.at("team", path, text+"none\r\nk k\r\nk")
	}
	d.at("team", "a/binary", "k\x00")
	d.at("team", "a/empty.txt", "")
	const skipped = "1 files are not text or are too large and were not searched.\n"

	for _, c := range []struct {
		args            []string
		out, errOut     string
		requests, lines int // at most, from a server that counts
	}{
		{[]string{"-c", "k"}, "a-b.txt:1502\na/x.txt:1502\nz/é \u4f60.txt:1502\n", skipped, 1, 0},
		{[]string{"-l", "k"}, "a-b.txt\na/x.txt\nz/é \u4f60.txt\n", skipped, 2, 100},
		{[]string{"-l", "-c", "k"}, "a-b.txt\na/x.txt\nz/é \u4f60.txt\n", skipped, 2, 100},
		{[]string{"-l", "(k)"}, "a-b.txt\na/x.txt\nz/é \u4f60.txt\n", skipped, 10, 4506},
		{[]string{"-c", "(k) (k)|k1$"}, "a-b.txt:2\na/x.txt:2\nz/é \u4f60.txt:2\n", skipped, 1, 6},
		{[]string{"-c", "-F", "(k)"}, "", skipped, 1, 0},
		{[]string{"-c", "-i", "-g", "*.txt", "K", "a"}, "a/x.txt:1502\n", "", 1, 0},
		{[]string{"-c", "k", "a/x.txt"}, "a/x.txt:1502\n", "", 1, 0},
		{[]string{"-c", "--limit", "1501", "k", "a/x.txt"}, "a/x.txt:1501\n", "", 3, 1502},
		{[]string{"-c", "--limit", "1503", "k"}, "a-b.txt:1502\na/x.txt:1\n", skipped, 2, 1503},
		{[]string{"-l", "--limit", "1503", "k"}, "a-b.txt\na/x.txt\n", skipped, 2, 1503},
		{[]string{"-c", "--json", "k", "a/x.txt"}, `{"count":1502,"path":"a/x.txt"}` + "\n", "", 1, 0},
		{[]string{"-c", "absent"}, "", skipped, 1, 0},
	} {
		status := 0
		if c.out == "" {
			status = ExitFailed
		}
		for _, old := range []bool{false, true} {
			w := wireGrep(d)
			w.old = old
			got := d.run(append([]string{"grep"}, c.args...)...)
			if got.status != status || got.out != c.out || got.errOut != c.errOut {
				t.Errorf("%q with an old server %v: got %+v, want status %d, %q and %q", c.args, old, got, status, c.out, c.errOut)
			}
			lines := 0
			for _, n := range w.sizes {
				lines += n
			}
			if !old && (len(w.limits) > c.requests || lines > c.lines) {
				t.Errorf("%q took %d requests and %d lines, want at most %d and %d", c.args, len(w.limits), lines, c.requests, c.lines)
			}
		}
	}
}

func TestGrepStopsBetweenPages(t *testing.T) {
	d := newDesk(t)
	text, _ := numbered("big.txt", 2350)
	d.at("team", "big.txt", text)
	w := wireGrep(d)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w.after = func(requests int) {
		if requests == 2 {
			cancel()
		}
	}
	var out, errOut bytes.Buffer
	env := Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, Getenv: d.getenv}
	status := run(ctx, env, []string{"grep", "k"})
	if n := strings.Count(out.String(), "\n"); status == 0 || len(w.limits) != 2 || n != 100 && n != 1100 {
		t.Errorf("status %d after %d requests and %d lines: %s", status, len(w.limits), n, errOut.String())
	}
}
