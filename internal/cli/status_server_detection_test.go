package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bonito-labs/drive/internal/server"
)

func TestStatusRunningServerSlowDrives(t *testing.T) {
	const instance = "slow-drives"
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/me":
			w.Header().Set(server.InstanceHeader, instance)
			w.WriteHeader(http.StatusUnauthorized)
		case "/v1/drives":
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer web.Close()
	dir := t.TempDir()
	if err := writeRun(dir, runInfo{URL: web.URL, Instance: instance}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	vars := computer{"BONITO_HOME": t.TempDir(), "BONITO_URL": web.URL, "BONITO_TOKEN": "t"}
	env := Env{Stdout: &out, Getenv: func(key string) string { return vars[key] }}
	if err := status(t.Context(), env, []string{"--data", dir, "--json"}); err != nil {
		t.Fatal(err)
	}
	var report statusReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.Running || len(report.Servers) != 1 || report.Servers[0].Error != "It did not answer in time." {
		t.Fatal(out.String())
	}
}
