package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestBrowserSetupBehindProxy(t *testing.T) {
	const (
		host  = "drive.example.com"
		code  = "o36Rb1E6An7o48GEr96g8T0mMH38aK5P"
		wrong = "incorrect-setup-code"
		stale = "obsolete-code"
	)
	home := filepath.Join(t.TempDir(), "bonito")
	var session *http.Cookie
	var owner string

	// The proxy terminates TLS, then sends plain HTTP with the public Host.
	visit := func(configured string, managed bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		var output bytes.Buffer
		vars := map[string]string{"BONITO_HOME": home, "BONITO_SETUP_CODE": configured}
		if managed {
			vars["BONITO_OIDC_ISSUER"] = "https://identity.example.com"
			vars["BONITO_OIDC_CLIENT_ID"] = "bonito"
			vars["BONITO_OIDC_CLIENT_SECRET"] = "private-issuer-value"
			vars["BONITO_OIDC_PROVIDER"] = "Work ID"
			vars["BONITO_MANAGED_MAX_ACCOUNTS"] = "5"
			vars["BONITO_MCP_OAUTH_REDIRECTS"] = "https://client.example.org/return"
		}
		env := Env{Stdin: strings.NewReader(""), Stdout: &output, Stderr: &output, Getenv: func(k string) string { return vars[k] }}
		done := make(chan struct{})
		var status int
		go func() {
			defer close(done)
			status = run(ctx, env, []string{"serve", "--behind-proxy", "--url", "https://" + host + ":443", "--listen", "127.0.0.1:0"})
		}()
		defer func() {
			cancel()
			<-done
			for _, secret := range []string{code, wrong, stale, "private-issuer-value"} {
				if strings.Contains(output.String(), secret) {
					t.Fatal("serve printed a secret")
				}
			}
			if status != 0 {
				t.Errorf("serve exited with %d: %s", status, output.String())
			}
		}()

		var local string
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for local == "" {
			select {
			case <-done:
				t.Fatal("serve stopped before publishing its local address")
			case <-ctx.Done():
				t.Fatal("waiting for serve to start", ctx.Err())
			case <-tick.C:
				if info, err := readRun(filepath.Join(home, "server")); err == nil {
					local = info.URL
				}
			}
		}
		request := func(path, input string, want int) (string, []*http.Cookie) {
			t.Helper()
			method := "GET"
			var body io.Reader
			if input != "" {
				method = "POST"
				body = strings.NewReader(`{"code":"` + input + `"}`)
			}
			req, err := http.NewRequestWithContext(ctx, method, local+path, body)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = host
			req.Header.Set("Origin", "https://"+host)
			req.Header.Set("Bonito-Console", "1")
			req.Header.Set("Content-Type", "application/json")
			if path == "/v1/me" {
				req.AddCookie(session)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != want || want != 200 && resp.Header.Get("Set-Cookie") != "" {
				t.Fatalf("%s %s returned %d, expected %d and no session on error", method, path, resp.StatusCode, want)
			}
			return strings.TrimSpace(string(data)), resp.Cookies()
		}

		if session == nil {
			if state, _ := request("/signin/managed", "", 200); state != `{"available":false}` {
				t.Fatal("offered provider sign-in before owner setup")
			}
			if state, _ := request("/v1/setup", "", 200); state != `{"available":true}` {
				t.Fatal("new HTTPS drive did not offer browser setup")
			}
			request("/v1/setup", wrong, 401)
			answer, cookies := request("/v1/setup", code, 200)
			if answer != `{"ok":true}` || len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly {
				t.Fatal("claim did not issue a secure browser session")
			}
			session = cookies[0]
		}
		// The console's first authenticated request confirms receipt of the cookie.
		raw, _ := request("/v1/me", "", 200)
		var me api.Me
		if err := json.Unmarshal([]byte(raw), &me); err != nil {
			t.Fatal(err)
		}
		if !me.User.Admin || me.User.Name != "Owner" || me.User.ID == "" || owner != "" && me.User.ID != owner {
			t.Error("the browser should stay signed in as the original Owner")
		}
		owner = me.User.ID
		if state, _ := request("/v1/setup", "", 200); state != `{"available":false}` {
			t.Fatal("claimed drive still offers setup")
		}
		request("/v1/setup", code, 409)
		state, _ := request("/signin/managed", "", 200)
		var login struct {
			Available, Signup bool
			Provider          string
		}
		if json.Unmarshal([]byte(state), &login) != nil || login.Available != managed || login.Signup != managed ||
			managed && login.Provider != "Work ID" || strings.Contains(state, "private-issuer-value") {
			t.Fatal("unexpected provider status behind proxy")
		}
		if managed {
			data, _ := request("/.well-known/oauth-protected-resource/mcp", "", 200)
			var meta struct{ Resource string }
			if json.Unmarshal([]byte(data), &meta) != nil || meta.Resource != "https://"+host+"/mcp" {
				t.Fatal("MCP resource did not use the public HTTPS address")
			}
		}
	}
	visit(code, true)
	visit(stale, false) // Turning off managed login cannot block a claimed drive.
	visit(code, true)   // Restoring the original value must not reopen setup.
}

func TestBrowserSetupCodeStaysOutOfChildren(t *testing.T) {
	t.Setenv("BONITO_SETUP_CODE", "only-for-serve")
	for _, bucket := range []bool{false, true} {
		for _, entry := range childEnv(bucket) {
			name, _, _ := strings.Cut(entry, "=")
			if strings.EqualFold(name, "BONITO_SETUP_CODE") {
				t.Errorf("child received BONITO_SETUP_CODE with bucket=%t", bucket)
			}
		}
	}
}
