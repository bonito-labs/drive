package relayregistry

import (
	"crypto/rand"
	"errors"
	"net/http"
	"net/netip"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/relaypool"
)

// Track only admitted attempts in a sliding window. The global cap bounds
// memory even if requests arrive from many different addresses.
type signupLimiter struct {
	mu       sync.Mutex
	attempts []attempt
}
type attempt struct {
	addr netip.Addr
	at   time.Time
}

func (l *signupLimiter) allow(remote string, now time.Time) bool {
	peer, err := netip.ParseAddrPort(remote)
	if err != nil {
		return false
	}
	addr := peer.Addr().Unmap()
	if addr.Is6() {
		addr = netip.PrefixFrom(addr, 64).Masked().Addr()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.attempts[:0]
	count := 0
	for _, a := range l.attempts {
		if now.Sub(a.at) >= time.Minute {
			continue
		}
		kept = append(kept, a)
		if a.addr == addr {
			count++
		}
	}
	l.attempts = kept
	if count >= 3 || len(kept) >= 30 {
		return false
	}
	l.attempts = append(kept, attempt{addr, now})
	return true
}

// Signup creates an opt-in public registration endpoint. Serve it directly
// over HTTPS. Limits use the TCP peer address, never forwarded headers.
func Signup(dir, host, pin string, firstPort, maxDrives int, activate func(relaypool.Tenant) error, rollback func(string) error) http.Handler {
	var limiter signupLimiter
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/signup", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Header.Get("Origin") != "" {
			http.Error(w, "use the Bonito CLI to register", http.StatusForbidden)
			return
		}
		if !limiter.allow(r.RemoteAddr, time.Now()) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "too many signup requests", http.StatusTooManyRequests)
			return
		}
		tenant, err := allocate(dir, host, firstPort, maxDrives, activate, rollback)
		if err != nil {
			http.Error(w, "relay signup unavailable", http.StatusServiceUnavailable)
			return
		}
		writeConfig(w, tenant, pin)
	})
	return mux
}

func allocate(dir, host string, firstPort, maxDrives int, activate func(relaypool.Tenant) error, rollback func(string) error) (relaypool.Tenant, error) {
	if firstPort < 1 || firstPort > 65534 || maxDrives < 1 || maxDrives > (65536-firstPort)/2 || activate == nil || rollback == nil {
		return relaypool.Tenant{}, errors.New("invalid signup configuration")
	}
	mu.Lock()
	defer mu.Unlock()
	records, err := read(dir)
	if err != nil {
		return relaypool.Tenant{}, err
	}
	used := make(map[int]bool, 2*len(records))
	for _, r := range records {
		used[r.PublicPort], used[r.ControlPort] = true, true
	}
	// Only a bind conflict can be retried. A failed save may also return
	// a socket error from rollback, in which case the listener may still exist.
	busy := errors.New("signup port pair in use")
	bind := func(t relaypool.Tenant) error {
		err := activate(t)
		const wsaAddrInUse = syscall.Errno(10048)
		if errors.Is(err, syscall.EADDRINUSE) ||
			(runtime.GOOS == "windows" && errors.Is(err, wsaAddrInUse)) {
			return busy
		}
		return err
	}
	for i := range maxDrives {
		p := firstPort + 2*i
		if used[p] || used[p+1] {
			continue
		}
		next := record{Host: host, PublicPort: p, ControlPort: p + 1, Token: rand.Text()}
		if err := commit(dir, records, next, bind, rollback); err != nil {
			if err == busy {
				continue
			}
			return relaypool.Tenant{}, err
		}
		return next.tenant(), nil
	}
	return relaypool.Tenant{}, errors.New("no free signup ports")
}
