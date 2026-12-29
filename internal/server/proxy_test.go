package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestClientBehindAProxy(t *testing.T) {
	s := &Server{}
	for _, c := range []struct {
		behind    bool
		peer      string
		forwarded []string
		want      string
	}{
		{false, "127.0.0.1:1", []string{"203.0.113.9"}, "127.0.0.1"},
		{true, "203.0.113.5:1", []string{"198.51.100.1"}, "203.0.113.5"},
		{true, "127.0.0.1:1", nil, "127.0.0.1"},
		{true, "127.0.0.1:1", []string{"1.1.1.1, 203.0.113.9"}, "203.0.113.9"},
		{true, "10.0.0.2:1", []string{"1.1.1.1", "203.0.113.9"}, "203.0.113.9"},
		{true, "172.17.0.1:1", []string{"1.1.1.1, 192.168.1.4"}, "192.168.1.4"}, // a client on the local network
		{true, "[::1]:1", []string{"[2001:db8::1]:443"}, "2001:db8::1"},
		{true, "[fd00::2]:1", []string{"2001:db8::1%eth0"}, "2001:db8::1"},
		{true, "[::ffff:10.0.0.2]:1", []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
		{true, "127.0.0.1:1", []string{"203.0.113.9, junk"}, "127.0.0.1"},
	} {
		s.behindProxy.Store(c.behind)
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.RemoteAddr = c.peer
		for _, v := range c.forwarded {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := s.client(r); got != c.want {
			t.Errorf("behind=%v from %s with %q: %s, want %s", c.behind, c.peer, c.forwarded, got, c.want)
		}
	}
	for address, want := range map[string]string{"203.0.113.9": "203.0.113.9", "2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64", "pipe": "pipe"} {
		if got := subnet(address); got != want {
			t.Errorf("subnet(%s) = %s, want %s", address, got, want)
		}
	}
}

func TestSignInLimitBehindAProxy(t *testing.T) {
	x := open(t)
	try := func(forwarded string) int {
		status, _, _ := x.ask("POST", "/v1/join/preview", `{"code":"no"}`, "X-Forwarded-For", forwarded)
		return status
	}
	runOut := func(forwarded func(int) string) {
		t.Helper()
		for i := range 4 * burst {
			if try(forwarded(i)) == http.StatusTooManyRequests {
				return
			}
		}
		t.Fatal("never limited")
	}
	x.s.behindProxy.Store(true)
	// What the client writes itself does not give it a new allowance.
	runOut(func(i int) string { return "10.1." + strconv.Itoa(i) + ".1, 2001:db8:0:1::" + strconv.Itoa(i+1) })
	if status := try("203.0.113.7"); status == http.StatusTooManyRequests {
		t.Fatal("others behind the proxy share one limit")
	}
	x.s.behindProxy.Store(false)
	runOut(func(i int) string { return "203.0.113." + strconv.Itoa(i) })
}
