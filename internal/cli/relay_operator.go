package cli

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/relaypool"
	"github.com/bonito-labs/drive/internal/relayregistry"
)

// Only the operator account can read the ephemeral loopback credentials.
// This handler is never mounted on the public enrollment listener.
type operatorEndpoint struct{ Address, Pin, Token string }
type operatorRequest struct {
	Action, Host  string
	Port, Control int
}

func (e operatorEndpoint) save(path string) error {
	f, err := privatefile.CreateTemp(path)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(e)
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func (e operatorEndpoint) handler(dir string, live *relaypool.Live, metrics http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "POST" || r.URL.Path != "/operator" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+e.Token)) != 1 {
			http.NotFound(w, r)
			return
		}
		var q operatorRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&q) != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		var err error
		switch q.Action {
		case "add":
			var code string
			code, err = relayregistry.Provision(dir, q.Host, q.Port, q.Control, live.Add, live.Remove)
			if err == nil {
				fmt.Fprintln(w, code)
			}
		case "remove":
			err = relayregistry.Revoke(dir, q.Port, live.Remove)
		case "list":
			err = listHosted(dir, w, live)
		case "metrics":
			tenants, loadErr := relayregistry.Load(dir)
			if loadErr != nil {
				err = loadErr
				break
			}
			metrics.ServeHTTP(w, r)
			fmt.Fprintf(w, "# TYPE bonito_relay_drives gauge\nbonito_relay_drives %d\n", len(tenants))
			fmt.Fprintf(w, "# HELP bonito_relay_unavailable_drives Assigned drives waiting for busy ports.\n# TYPE bonito_relay_unavailable_drives gauge\nbonito_relay_unavailable_drives %d\n", live.Unavailable())
		default:
			http.Error(w, "unknown action", 400)
		}
		if err != nil {
			http.Error(w, err.Error(), 409)
		}
	})
}

func relayRequestLive(ctx context.Context, env Env, dir string, q operatorRequest) error {
	path := filepath.Join(dir, "operator.json")
	if err := privatefile.CheckFile(path); err != nil {
		return fmt.Errorf("relay operator endpoint unavailable: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var e operatorEndpoint
	if json.Unmarshal(data, &e) != nil || e.Token == "" {
		return errors.New("invalid relay operator endpoint")
	}
	body, err := json.Marshal(q)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://"+e.Address+"/operator", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+e.Token)
	tr := &http.Transport{TLSClientConfig: client.PinnedTLS(e.Pin)}
	defer tr.CloseIdleConnections()
	c := http.Client{Transport: tr, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("relay operator: %s", clean(string(b)))
	}
	_, err = io.Copy(env.Stdout, resp.Body)
	return err
}

func listHosted(dir string, w io.Writer, live *relaypool.Live) error {
	tenants, err := relayregistry.Load(dir)
	if err != nil {
		return err
	}
	for _, t := range tenants {
		state := ""
		if live != nil && live.WaitingForPort(t.Public) {
			state = " (port busy, retrying)"
		}
		if _, err := fmt.Fprintln(w, t.Public, t.Control+state); err != nil {
			return err
		}
	}
	return nil
}
