package security

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/bonito-labs/drive/internal/api"
)

// rss is the resident memory of a process in bytes.
func rss(pid int) int64 {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	kib, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	return kib << 10
}

// growth sends one request with a token that can only read and returns how far
// the server's memory rose while it was answered.
func growth(t *testing.T, s *served, method, path, body string) (int64, int) {
	made, err := s.account(s.token).CreateToken(t.Context(), api.TokenRequest{
		Label: "reader", Kind: api.AgentToken, Grants: []api.Grant{{Drive: s.drive}},
	})
	if err != nil {
		t.Fatal(err)
	}
	before := rss(s.cmd.Process.Pid)
	if before == 0 {
		t.Skip("cannot read the memory of a process here")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+made.Secret)
	status := make(chan int, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			status <- 0
			return
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		status <- res.StatusCode
	}()
	peak := before
	for {
		select {
		case code := <-status:
			return max(peak, rss(s.cmd.Process.Pid)) - before, code
		case <-time.After(5 * time.Millisecond):
			peak = max(peak, rss(s.cmd.Process.Pid))
		}
	}
}

// repeated is a JSON list of about size bytes.
func repeated(open, item, end string, size int) string {
	return open + strings.Repeat(item+",", size/(len(item)+1)) + item + end
}

// TestServerMemory sends one hostile request of each kind, each to a new server
// so that memory kept from one does not hide the next.
func TestServerMemory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("memory is read with ps")
	}
	useServerKnown(t)
	const size = 3 << 20
	// A request may cost a multiple of its size, not of the number of things in it.
	const limit = 128 << 20
	for _, c := range []struct {
		name, method, path, body string
	}{
		{"CommitBodyMemory", "POST", "/commits", repeated(`{"key":"k","ops":[`, "{}", "]}", size)},
		{"MissingBlocksBodyMemory", "POST", "/blocks/missing", repeated(`{"hashes":[`, `""`, "]}", size)},
		{"GrepPatternMemory", "POST", "/grep", `{"pattern":"` + strings.Repeat("a{1000}", 1000) + `"}`},
		{"BlockBodyMemory", "PUT", "/blocks/" + api.HashBlock(nil), strings.Repeat("x", api.BlockSize)},
		{"QueryMemory", "GET", "/entries?" + strings.Repeat("a&", 100_000), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Each takes a server process, so -short keeps to the commit.
			if testing.Short() && c.name != "CommitBodyMemory" {
				t.Skip("slow: run without -short")
			}
			t.Parallel()
			s := serveProcess(t)
			grown, status := growth(t, s, c.method, "/v1/drives/"+s.drive+c.path, c.body)
			t.Logf("%d bytes sent, memory rose %d MiB, status %d", len(c.body), grown>>20, status)
			var problems []string
			if grown > limit {
				problems = []string{fmt.Sprintf("one %d MiB request from a read-only token raised memory by %d MiB (status %d)", len(c.body)>>20, grown>>20, status)}
			} else if status == 0 || status >= 500 {
				problems = []string{fmt.Sprintf("status %d", status)}
			}
			verdict(t, c.name, problems)
		})
	}
}

// waitsForBody reports whether the server keeps a connection open after a
// request announced a body and then stopped sending it.
func waitsForBody(t *testing.T, s *served, path, auth string, wait time.Duration) bool {
	host := strings.TrimPrefix(s.url, "http://")
	conn, err := net.DialTimeout("tcp", host, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\n%sContent-Length: 1000\r\n\r\n{", path, host, auth)
	conn.SetReadDeadline(time.Now().Add(wait))
	_, err = io.Copy(io.Discard, conn)
	timeout, ok := err.(net.Error)
	return ok && timeout.Timeout()
}

func TestServerStalledBodies(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: run without -short")
	}
	useServerKnown(t)
	s := serveProcess(t)
	// Longer than the header timeout serve sets.
	const wait = 15 * time.Second
	for _, c := range [][3]string{
		{"StalledBodyWithoutTokenDropped", "/v1/tokens", ""},
		{"StalledBodyWithTokenDropped", "/v1/drives/" + s.drive + "/commits", "Authorization: Bearer " + s.token + "\r\n"},
	} {
		t.Run(c[0], func(t *testing.T) {
			var problems []string
			if waitsForBody(t, s, c[1], c[2], wait) {
				problems = []string{fmt.Sprintf("after %v the server still holds a request with 999 bytes of body to come", wait)}
			}
			verdict(t, c[0], problems)
		})
	}
}

// acts reports the first character of output that a terminal would act on.
func acts(out string) string {
	for i, r := range out {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			return fmt.Sprintf("%q", out[max(0, i-30):min(len(out), i+30)])
		}
	}
	return ""
}

func TestServerTerminalOutput(t *testing.T) {
	useServerKnown(t)
	s := serveProcess(t)
	d, err := s.account(s.token).Open(t.Context(), s.drive)
	if err != nil {
		t.Fatal(err)
	}
	// A direction mark is legal in a file name.
	const name = "invoice\u200egpj.exe"
	_, err = d.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(), Message: "\x1b[2Jmessage", Session: "\x1b]0;title\a", Ops: []api.Op{put(name, "needle\n", 0)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("CLIPrintsNoControlCharacters", func(t *testing.T) {
		var problems []string
		for _, args := range [][]string{
			{"ls"}, {"ls", "-l", "-r"}, {"stat", name}, {"find"}, {"drive", "list"}, {"member", "list"}, {"token", "list"},
			{"stat", "--json", name}, {"ls", "--json"}, {"ls", "no\x1b[2Jthing"}, {"cat", "no\x1b]0;x\athing"},
			{"ls", "--drive", "no\x1b[2J"}, {"no\x1b[2J"},
		} {
			if found := acts(s.cli(args...)); found != "" {
				problems = append(problems, fmt.Sprintf("bonito %q prints %s", args, found))
			}
		}
		if out := s.cli("ls"); !strings.Contains(out, "gpj.exe") {
			problems = append(problems, "setup: ls does not list the file: "+out)
		}
		verdict(t, "CLIPrintsNoControlCharacters", problems)
	})
	t.Run("ServeLogsNothingHostile", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), "GET", s.url+"/v1/drives/x%0a%1b[2J/entries", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+s.token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		logs := s.logs.read()
		var problems []string
		if found := acts(logs); found != "" {
			problems = append(problems, "the log has "+found)
		}
		if strings.Contains(logs, s.token) {
			problems = append(problems, "the log has the token")
		}
		verdict(t, "ServeLogsNothingHostile", problems)
	})
}
