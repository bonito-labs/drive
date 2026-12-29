package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDownIfInstance(t *testing.T) {
	c := newComputer(t)
	home := c["BONITO_HOME"]
	first := c.up(t)
	run, ok := running(context.Background(), first.Data)
	if !ok {
		t.Fatal("server did not answer")
	}
	tools := useFake(t)
	refuse := func(args ...string) {
		t.Helper()
		before := readAutostart(home)
		r := c.run(append([]string{"down"}, args...)...)
		if r.status == 0 || !strings.Contains(r.errOut, "instance") {
			t.Fatalf("expected instance refusal, got %+v", r)
		}
		if after := readAutostart(home); after.Down != before.Down || after.Start != nil || len(tools.calls) != 0 {
			t.Fatalf("changed login state: %+v, calls %v", after, tools.calls)
		}
	}
	refuse("--if-instance=", "--data", first.Data)
	refuse("--if-instance=other", "--no-login")
	refuse("--if-instance=other", "--data", first.Data, "--no-login")
	stale := run
	stale.Instance = "stale"
	if err := writeRun(first.Data, stale); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if current, err := readRun(first.Data); err == nil && current.Instance == stale.Instance {
			if err := writeRun(first.Data, run); err != nil {
				t.Error(err)
			}
		}
	})
	refuse("--if-instance=stale", "--data", first.Data)
	if err := writeRun(first.Data, run); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "config.json")
	t.Cleanup(func() { os.Remove(config) })
	if err := os.WriteFile(config, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	refuse("--if-instance=other", "--data", first.Data)
	c.ok(t, "down", "--if-instance="+run.Instance, "--data", first.Data)
	if processAlive(run.PID) {
		t.Fatal("matching server still running")
	}
	refuse("--if-instance="+run.Instance, "--data", first.Data)
}

func TestUpJSONServerInstance(t *testing.T) {
	c := newComputer(t)
	for _, started := range []bool{true, false} {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(c.ok(t, "up", "--json").out), &fields); err != nil {
			t.Fatal(err)
		}
		run, ok := running(context.Background(), filepath.Join(c["BONITO_HOME"], "server"))
		value, present := fields["server_instance"]
		if !ok || present != started || started && string(value) != `"`+run.Instance+`"` {
			t.Fatalf("started=%v, unexpected server_instance", started)
		}
	}
}
