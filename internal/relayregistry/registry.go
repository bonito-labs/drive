// Package relayregistry provisions hosted Bonito relays. Callers hold the
// service directory's process lock for both offline edits and online serving.
// Live callbacks run under the registry mutex and must not call back into it.
package relayregistry

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/relay"
	"github.com/bonito-labs/drive/internal/relaypool"
)

// Serialize updates across all HTTP requests, including separate handlers.
// A listener callback waiting to mark a signup active must be able to
// cancel while its removal holds the lock and waits for the listener.
var mu = semaphore.NewWeighted(1)

const filename = "tenants.json"

type record struct {
	Host                    string
	PublicPort, ControlPort int
	Token                   string
	Activation              [sha256.Size]byte // zero once redeemed

	// Only self-service allocations carry these timestamps. Records from
	// older versions or made by an operator have no automatic expiry.
	SignedUpAt    time.Time `json:",omitzero"`
	FirstActiveAt time.Time `json:",omitzero"`
}

func (r record) tenant() relaypool.Tenant {
	return relaypool.Tenant{
		Public:  net.JoinHostPort(r.Host, strconv.Itoa(r.PublicPort)),
		Control: net.JoinHostPort(r.Host, strconv.Itoa(r.ControlPort)),
		Token:   r.Token,
	}
}

func validate(records []record) error {
	ports := make(map[int]bool)
	tokens := make(map[string]bool)
	pending := make(map[[sha256.Size]byte]bool)
	for _, r := range records {
		if ip, err := netip.ParseAddr(r.Host); err == nil {
			if ip.IsUnspecified() || ip.Zone() != "" {
				return errors.New("invalid relay IP")
			}
		} else if r.Host == "" || strings.ContainsAny(r.Host, "/:@ *?#\\\t\r\n") {
			return errors.New("invalid relay host")
		}
		for _, p := range []int{r.PublicPort, r.ControlPort} {
			if p < 1 || p > 65535 || ports[p] {
				return fmt.Errorf("invalid or already assigned relay port %d", p)
			}
			ports[p] = true
		}
		if len(r.Token) < 26 || !relay.ValidSecret(r.Token) || tokens[r.Token] {
			return errors.New("invalid relay token in registry")
		}
		tokens[r.Token] = true
		if r.Activation != [sha256.Size]byte{} {
			if !r.SignedUpAt.IsZero() {
				return errors.New("operator invitation cannot be a self-service signup")
			}
			if pending[r.Activation] {
				return errors.New("repeated activation code in registry")
			}
			pending[r.Activation] = true
		}
	}
	return nil
}

func read(dir string) ([]record, error) {
	if err := privatefile.CheckCache(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, filename)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err := privatefile.CheckFile(path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var records []record
	if json.Unmarshal(data, &records) != nil || records == nil {
		return nil, errors.New("invalid relay registry")
	}
	return records, validate(records)
}

func save(dir string, records []record) error {
	path := filepath.Join(dir, filename)
	f, err := privatefile.CreateTemp(path)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(records)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Add reserves one port pair and returns its one-time enrollment code.
func Add(dir, host string, publicPort, controlPort int) (string, error) {
	return Provision(dir, host, publicPort, controlPort, nil, nil)
}

// Provision reserves and activates one drive, then returns its enrollment code.
// The callbacks must either both be set or both be nil for offline edits.
func Provision(dir, host string, publicPort, controlPort int, activate func(relaypool.Tenant) error, rollback func(string) error) (string, error) {
	mu.Acquire(context.Background(), 1)
	defer mu.Release(1)
	records, err := read(dir)
	if err != nil {
		return "", err
	}
	code := rand.Text()
	next := record{Host: host, PublicPort: publicPort, ControlPort: controlPort, Token: rand.Text(), Activation: sha256.Sum256([]byte(code))}
	if err := commit(dir, records, next, activate, rollback); err != nil {
		return "", err
	}
	return code, nil
}

// Bind before writing so an unavailable port cannot strand a registration.
// Until the write succeeds, no client has received a token or activation code.
func commit(dir string, records []record, next record, activate func(relaypool.Tenant) error, rollback func(string) error) error {
	if (activate == nil) != (rollback == nil) {
		return errors.New("both activation and rollback callbacks are required")
	}
	records = append(records, next)
	if err := validate(records); err != nil {
		return err
	}
	if activate == nil {
		return save(dir, records)
	}
	t := next.tenant()
	if err := activate(t); err != nil {
		return err
	}
	if err := save(dir, records); err != nil {
		return errors.Join(err, rollback(t.Public))
	}
	return nil
}

// Remove revokes both pending enrollment and future host registrations.
func Remove(dir string, publicPort int) error {
	return Revoke(dir, publicPort, nil)
}

// Revoke removes an assignment and disconnects its active relay. Use a nil
// callback for offline edits. A failed disconnect restores the registration.
func Revoke(dir string, publicPort int, deactivate func(string) error) error {
	mu.Acquire(context.Background(), 1)
	defer mu.Release(1)
	records, err := read(dir)
	if err != nil {
		return err
	}
	for i, r := range records {
		if r.PublicPort == publicPort {
			if err := save(dir, slices.Delete(slices.Clone(records), i, i+1)); err != nil {
				return err
			}
			if deactivate != nil {
				if err := deactivate(r.tenant().Public); err != nil {
					return errors.Join(err, save(dir, records))
				}
			}
			return nil
		}
	}
	return fmt.Errorf("no relay on public port %d", publicPort)
}

// Load returns all configured tenants, including those awaiting enrollment.
func Load(dir string) ([]relaypool.Tenant, error) {
	mu.Acquire(context.Background(), 1)
	defer mu.Release(1)
	records, err := read(dir)
	if err != nil {
		return nil, err
	}
	tenants := make([]relaypool.Tenant, len(records))
	for i, r := range records {
		tenants[i] = r.tenant()
	}
	return tenants, nil
}

func redeem(dir, code string) (relaypool.Tenant, bool, error) {
	mu.Acquire(context.Background(), 1)
	defer mu.Release(1)
	records, err := read(dir)
	if err != nil {
		return relaypool.Tenant{}, false, err
	}
	digest := sha256.Sum256([]byte(code))
	for i, r := range records {
		if r.Activation != digest {
			continue
		}
		// Commit before returning the secret. A lost response requires re-issuing
		// the tenant, but a code cannot be replayed after a service restart.
		records[i].Activation = [sha256.Size]byte{}
		if err := save(dir, records); err != nil {
			return relaypool.Tenant{}, false, err
		}
		return r.tenant(), true, nil
	}
	return relaypool.Tenant{}, false, nil
}

// Handler exchanges a bearer code for a single relay configuration. Serve
// only over verified HTTPS or behind a trusted TLS terminator on loopback.
func Handler(dir, pin string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/relay", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		code, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(r.Header.Values("Authorization")) != 1 || len(code) < 26 || len(code) > 128 {
			http.Error(w, "invalid activation code", http.StatusUnauthorized)
			return
		}
		tenant, ok, err := redeem(dir, code)
		if err != nil {
			http.Error(w, "relay registry unavailable", http.StatusServiceUnavailable)
			return
		}
		if !ok {
			http.Error(w, "invalid activation code", http.StatusUnauthorized)
			return
		}
		writeConfig(w, tenant, pin)
	})
	return mux
}

func writeConfig(w http.ResponseWriter, tenant relaypool.Tenant, pin string) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"public": tenant.Public, "control": tenant.Control, "token": tenant.Token, "pin": pin})
}
