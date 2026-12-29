//go:build unix

package gate

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/test/harness"
)

const lanDelay = 5 * time.Millisecond

// drive makes a drive on a new server.
func (g *gate) drive(name string) *harness.Server {
	g.Helper()
	server := g.server(harness.Options{})
	admin := g.signedIn(server.URL, server.Token, name)
	g.run(admin, harness.CreateDriveArgs(name)...)
	return server
}

func (g *gate) proxy(server *harness.Server) *harness.Proxy {
	g.Helper()
	p, err := harness.NewProxy(server.URL)
	g.must(err)
	g.Cleanup(func() { p.Close() })
	return p
}

func saveRename(name string, data []byte) error {
	temp := filepath.Join(filepath.Dir(name), "."+filepath.Base(name)+".swp.tmp")
	if err := os.WriteFile(temp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(temp, name)
}

func saveInPlace(name string, data []byte) error { return os.WriteFile(name, data, 0o644) }

func percentile(sorted []time.Duration, p int) time.Duration {
	return sorted[max(0, (len(sorted)*p+99)/100-1)]
}

func ms(d time.Duration) string { return fmt.Sprintf("%.0f", float64(d.Microseconds())/1000) }

func TestFastSync(t *testing.T) {
	g := start(t)
	saves := 200
	if n, err := strconv.Atoi(os.Getenv("BONITO_GATE_SAVES")); err == nil && n > 0 {
		saves = n
	}
	server := g.drive("sync")
	var proxies []*harness.Proxy
	var dirs []string
	for range 2 {
		p := g.proxy(server)
		proxies = append(proxies, p)
		dirs = append(dirs, g.mount(g.signedIn(p.URL, server.Token, "sync"), "sync"))
	}
	a, b := dirs[0], dirs[1]

	nets := []struct {
		name  string
		delay time.Duration
	}{{"loopback", 0}, {"simulated +5 ms each way", lanDelay}}
	sizes := []struct {
		name  string
		bytes int
	}{{"1K", 1 << 10}, {"64K", 64 << 10}, {"1M", 1 << 20}}
	patterns := []struct {
		name string
		save func(string, []byte) error
	}{{"rename", saveRename}, {"in place", saveInPlace}}

	var worst time.Duration
	var lost int
	for _, net := range nets {
		for _, p := range proxies {
			p.Delay(net.delay)
		}
		took := roundTrip(g, proxies[0].URL)
		if took < 2*net.delay {
			g.broken("the proxy did not delay: a request took %s", took)
		}
		for _, size := range sizes {
			var cells string
			for _, pattern := range patterns {
				name := fmt.Sprintf("f-%d-%s-%d", net.delay.Milliseconds(), size.name, len(pattern.name))
				first := random(size.bytes)
				g.must(os.WriteFile(filepath.Join(a, name), first, 0o644))
				g.must(eventually(g.ctx, 60*time.Second, fileIs(filepath.Join(b, name), string(first))))
				before := proxies[1].Bytes(harness.FromServer)
				var times []time.Duration
				for i := 0; i < saves && lost < 3; i++ {
					data := random(size.bytes)
					began := time.Now()
					g.must(pattern.save(filepath.Join(a, name), data))
					for {
						got, err := os.ReadFile(filepath.Join(b, name))
						if err == nil && bytes.Equal(got, data) {
							times = append(times, time.Since(began))
							break
						}
						if time.Since(began) > 20*time.Second || g.ctx.Err() != nil {
							lost++
							g.broken("%s %s %s: save %d did not arrive in 20 s (read %d bytes, %v)", net.name, size.name, pattern.name, i, len(got), err)
							break
						}
						time.Sleep(2 * time.Millisecond)
					}
				}
				if len(times) < saves {
					g.broken("%s %s %s: only %d of %d saves arrived", net.name, size.name, pattern.name, len(times), saves)
					continue
				}
				// What B read has to have come over the network.
				if moved := proxies[1].Bytes(harness.FromServer) - before; moved < int64(saves*size.bytes) {
					g.broken("%s %s: B fetched %d bytes for %d saves of %d", net.name, size.name, moved, saves, size.bytes)
				}
				slices.Sort(times)
				p95, top := percentile(times, 95), times[len(times)-1]
				worst = max(worst, p95)
				cells += fmt.Sprintf(" %s %s/%s/%s", pattern.name, ms(percentile(times, 50)), ms(p95), ms(top))
				if p95 >= time.Second {
					g.broken("%s %s %s: p95 %s ms", net.name, size.name, pattern.name, ms(p95))
				}
			}
			g.note("%s %s p50/p95/max ms:%s", net.name, size.name, cells)
		}
	}

	// A copy beside the file would mean a save was taken for a conflict.
	want := len(nets) * len(sizes) * len(patterns)
	err := eventually(g.ctx, 30*time.Second, func() error {
		var names []string
		err := filepath.WalkDir(b, func(path string, d fs.DirEntry, err error) error {
			// AppleDouble files are macOS's own and reported below.
			if err == nil && !d.IsDir() && !strings.HasPrefix(d.Name(), "._") {
				names = append(names, d.Name())
			}
			return err
		})
		if err == nil && len(names) != want {
			err = fmt.Errorf("B holds %d files, not %d: %v", len(names), want, names)
		}
		return err
	})
	if err != nil {
		g.broken("%v", err)
	}
	listed := g.run(g.signedIn(server.URL, server.Token, "sync"), "ls")
	if strings.Contains(listed, "._") {
		g.note("macOS AppleDouble files (._*) from the mount reach the drive")
	}
	if saves < 200 {
		g.open("only %d saves per cell, the gate asks for 200", saves)
	}
	g.note("worst p95 %s ms; two mounts on one Mac, %d saves per cell, reader polls by reading; a LAN is simulated, not measured", ms(worst), saves)
}

// roundTrip is what one request through the proxy takes.
func roundTrip(g *gate, url string) time.Duration {
	ctx, cancel := context.WithTimeout(g.ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+harness.ProbePath, nil)
	g.must(err)
	began := time.Now()
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	g.must(err)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return time.Since(began)
}
