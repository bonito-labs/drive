package cli

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mcp"
	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/server"
	"github.com/bonito-labs/drive/internal/store"
	"github.com/bonito-labs/drive/web"
)

// The addresses a server listens on. Tests replace them.
var (
	localAddress = "127.0.0.1:7420"
	lanAddress   = "" // "" means port 7421 on all interfaces
	httpsAddress = "" // of a domain; "" means :443
	httpAddress  = "" // of a domain; "" means :80
)

func init() {
	register(Command{Name: "serve", Summary: "Run a server in this terminal", Run: serve})
}

func serve(ctx context.Context, env Env, args []string) error {
	fs := flags("serve")
	hosted := fs.Bool("hosted", false, "use the hosted relay saved by bonito relay-connect for this run")
	relayFile := fs.String("relay", "", relayHelp)
	rememberRelay := fs.Bool("remember-relay", false, rememberRelayHelp)
	data := fs.String("data", "", "`FOLDER` that holds the drives (default: the Bonito folder of this computer)")
	listen := fs.String("listen", localAddress, "`ADDRESS` to listen on, on this computer only")
	lan := fs.String("lan", "", "share with the local network on this `ADDRESS`, such as 0.0.0.0:7421")
	public := fs.String("url", "", "public `URL` of a proxy or tunnel in front, used in links")
	proxied := fs.Bool("behind-proxy", false, "let --listen reach other computers without encryption, for a container or a proxy in front")
	bucket := fs.String("bucket", "", "keep large files in this S3 `BUCKET`, such as s3://name?region=eu-west-1; the server remembers it")
	drive := fs.String("drive", "Drive", "`NAME` of the first drive of a new server")
	name := fs.String("name", "", "`NAME` people see for this server (default: this computer's name)")
	domain := fs.String("domain", "", domainHelp)
	if _, ok, err := parse(env, fs, args, "serve [options]", 0); !ok {
		return err
	}
	if err := selectRelay(env, *hosted, relayFile); err != nil {
		return err
	}
	if *rememberRelay && *relayFile == "" {
		return Usagef("--remember-relay requires --hosted or --relay.")
	}
	if *relayFile != "" && (*public != "" || *proxied || *lan != "" || *domain != "") {
		return Usagef("--relay cannot be combined with --url, --behind-proxy, --lan or --domain.")
	}
	relayConfig, err := server.ReadRelay(*relayFile)
	if err != nil {
		return err
	}
	if *public != "" {
		if u, err := url.Parse(*public); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Usagef("--url must look like https://drive.example.com.")
		}
	}
	if err := checkDomain(domain); err != nil {
		return err
	}
	managed, err := managedSignIn(env, *public, *domain)
	if err != nil {
		return err
	}
	redirects, err := mcpRedirects(env, *public, *domain)
	if err != nil {
		return err
	}
	if *proxied && *lan != "" {
		return Usagef("use --lan or --behind-proxy, not both.")
	}
	dir, err := dataFolder(env, *data)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := checkFirstDrive(dir, *drive); err != nil {
		return err
	}
	// Where it listens is kept too, except in a container.
	listenFile := filepath.Join(dir, "listen")
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "listen" })
	if !given && !*proxied {
		if kept, err := os.ReadFile(listenFile); err == nil {
			*listen = strings.TrimSpace(string(kept))
		} else if *listen, err = freeAddress(*listen); err != nil {
			return err
		}
	}
	// The name is kept, so that a later start without --name has it too.
	nameFile := filepath.Join(dir, "name")
	if *name == "" {
		if kept, err := os.ReadFile(nameFile); err == nil {
			*name = strings.TrimSpace(string(kept))
		}
	}
	mcp.Version = Version
	log := slog.New(slog.NewTextHandler(env.Stderr, nil))
	link, opened, err := openCloud(ctx, env, dir, log)
	if err != nil {
		return err
	}
	if link != nil {
		if *bucket != "" {
			return Usagef("--bucket is for a server of its own. This computer keeps its drives in cloud storage already.")
		}
		defer link.Close()
	}
	s, err := server.New(server.Config{
		Data: dir, Bucket: *bucket, Name: cmp.Or(*name, hostName()), Version: Version, Console: web.Handler(), MCP: mcp.Handler,
		Log: log, Cloud: link, SetupCode: env.Getenv("BONITO_SETUP_CODE"), Managed: managed, MCPRedirects: redirects,
	})
	if err != nil {
		return err
	}
	defer s.Close()
	if err := opened(); err != nil {
		return err
	}
	if *name != "" {
		if err := keepLine(nameFile, *name); err != nil {
			return err
		}
	}

	run := runInfo{PID: os.Getpid(), Instance: rand.Text(), Started: time.Now().UTC(), Version: Version}
	explicitNetwork := *relayFile != "" || *public != "" || *proxied || *lan != "" || *domain != ""
	if !explicitNetwork {
		relayConfig, err = s.RestoreRelay(ctx)
		if err != nil {
			run.RelayProblem = "Bonito could not restore the saved relay. Relay sharing is off. Check the configuration before using --remember-relay again."
			fmt.Fprintln(env.Stderr, run.RelayProblem, clean(err.Error()))
		}
	}
	defer func() {
		if now, err := readRun(dir); err == nil && now.Instance == run.Instance {
			os.Remove(filepath.Join(dir, runFile))
		}
	}()
	return s.Serve(ctx, server.Listen{
		Local: *listen, LAN: cmp.Or(*lan, lanAddress), URL: *public, BehindProxy: *proxied, Instance: run.Instance,
		Domain: *domain, HTTPS: httpsAddress, HTTP: httpAddress, Relay: relayConfig, RequireLAN: *lan != "" && *domain == "",
		ACME: server.ACME{URL: env.Getenv("BONITO_ACME_URL"), CA: env.Getenv("BONITO_ACME_CA")},
		Ready: func(local string) error {
			if err := signInHere(ctx, env, s, dir, local, *drive); err != nil {
				return err
			}
			if *lan != "" || relayConfig != nil {
				if _, err := s.Share(ctx, true); err != nil {
					return err
				}
			}
			if !*proxied {
				if err := keepLine(listenFile, *listen); err != nil {
					return err
				}
			}
			if explicitNetwork {
				file := ""
				if *rememberRelay {
					file = *relayFile
				}
				if err := s.SetRelayRestart(file); err != nil {
					return err
				}
			} else if run.RelayProblem != "" {
				if err := s.SetRelayRestart(""); err != nil {
					fmt.Fprintln(env.Stderr, clean(err.Error()))
				}
			}
			run.URL = local
			if err := writeRun(dir, run); err != nil {
				return err
			}
			fmt.Fprintf(env.Stderr, "Serving %s at %s\n", dir, local)
			if role := s.Role(); role != server.Leader {
				fmt.Fprintf(env.Stderr, "This server is a %s one. bonito status says more.\n", role)
			}
			if link != nil {
				state := link.State()
				printCloud(env.Stderr, &state)
			}
			if d := s.Domain(); d != "" {
				fmt.Fprintf(env.Stderr, "Also at https://%s. To sign in another computer: bonito invite --me\n", d)
			}
			if p := s.Place(); relayConfig != nil && p.Fingerprint == "" {
				fmt.Fprintln(env.Stderr, pendingRelay)
			} else if relayConfig != nil {
				fmt.Fprintf(env.Stderr, "Shared through Bonito relay at %s. Use bonito invite --me to add another computer.\n", p.URL)
			} else if s.Shared() {
				fmt.Fprintf(env.Stderr, "Shared with the local network at %s, certificate %s\n", p.URL, p.Fingerprint)
			}
			return nil
		},
	})
}

// serviceUser runs the server up --domain sets up, and is nobody's name.
const serviceUser = "bonito"

const domainHelp = "serve https://`DOMAIN` with a certificate from Let's Encrypt, whose terms this accepts; the server remembers it, and none forgets it"

func checkDomain(domain *string) error {
	if *domain == "" || *domain == server.NoDomain {
		return nil
	}
	clean, err := server.CleanDomain(*domain)
	if err != nil {
		return Usagef("%s", err)
	}
	*domain = clean
	return nil
}

// freeAddress is wanted, or the same with the next port that nothing uses.
func freeAddress(wanted string) (string, error) {
	host, port, err := net.SplitHostPort(wanted)
	if err != nil {
		return "", err
	}
	first, err := strconv.Atoi(port)
	if err != nil || first == 0 {
		return wanted, err
	}
	for n := range 50 {
		address := net.JoinHostPort(host, strconv.Itoa(first+n))
		if l, err := net.Listen("tcp", address); err == nil {
			return address, l.Close()
		}
	}
	return wanted, nil
}

// signInHere makes the person at the keyboard the owner of a new server with one
// drive and signs this computer in. On a server it is already signed in to, it brings the
// saved address up to date.
func signInHere(ctx context.Context, env Env, s *server.Server, dir, local, drive string) error {
	if s.Role() != server.Leader {
		return nil
	}
	empty, err := s.Store.Empty(ctx)
	if err != nil {
		return err
	}
	if !empty {
		return config.Update(env.Getenv, func(c *config.Config) error {
			for i, saved := range c.Servers {
				if _, err := s.Store.Account(saved.Token, ""); err == nil && onThisComputer(saved.URL) {
					c.Servers[i].MoveTo(local)
				}
			}
			return nil
		})
	}
	name := "Owner"
	if u, err := user.Current(); err == nil && u.Username != serviceUser && env.Getenv("BONITO_SETUP_CODE") == "" {
		name = cmp.Or(u.Name, u.Username, name)
	}
	// If this breaks off before the end, the next bonito up finishes it.
	marker := filepath.Join(dir, signInFile)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return err
	}
	token, err := s.SetupOwner(ctx, name, hostName())
	if err != nil {
		return err
	}
	account, err := s.Store.Account(token.Secret, "")
	if err != nil {
		return err
	}
	first, err := account.CreateDrive(ctx, drive)
	if err != nil {
		return err
	}
	if err := config.Update(env.Getenv, func(c *config.Config) error {
		saved := config.Server{Name: freeName(c, "local"), URL: local, Token: token.Secret, Drive: first.Name}
		c.Set(saved)
		if c.Default == "" {
			c.Default = saved.Name + "/" + first.Name
		}
		return nil
	}); err != nil {
		return err
	}
	if err := os.Remove(marker); err != nil {
		return err
	}
	fmt.Fprintf(env.Stderr, "Made a new server with you, %s, as its owner and a drive called %s. This computer is signed in to it.\n", clean(name), clean(first.Name))
	return nil
}

// checkFirstDrive refuses a name for the drive of a new server before anything
// is made.
func checkFirstDrive(dir, drive string) error {
	if _, err := os.Stat(filepath.Join(dir, "bonito.db")); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_, err := store.DriveName(drive)
	return err
}

func hostName() string {
	name, _ := os.Hostname()
	name, _, _ = strings.Cut(name, ".")
	return cmp.Or(name, "this computer")
}

// freeName makes a name for a saved server that no other one has.
func freeName(c *config.Config, wanted string) string {
	wanted = strings.Join(strings.FieldsFunc(strings.ToLower(clean(wanted)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '.' && r != '_'
	}), "-")
	wanted = cmp.Or(wanted, "server")
	name := wanted
	for n := 2; slices.ContainsFunc(c.Servers, func(s config.Server) bool { return s.Name == name }); n++ {
		name = fmt.Sprintf("%s-%d", wanted, n)
	}
	return name
}

// onThisComputer reports whether an address leads back to this computer.
func onThisComputer(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

// runInfo is run.json, which says where the running server of a data folder is.
type runInfo struct {
	PID          int       `json:"pid"`
	URL          string    `json:"url"`
	Started      time.Time `json:"started"`
	Version      string    `json:"version"`
	RelayProblem string    `json:"relay_problem,omitempty"`
	Instance     string    `json:"instance"`
}

const runFile = "run.json"

func dataFolder(env Env, given string) (string, error) {
	if given == "" {
		c, err := config.Load(env.Getenv)
		if err != nil {
			return "", err
		}
		if c.Dir() == "" {
			return "", errors.New("Cannot find the config folder. Set BONITO_HOME to a folder.")
		}
		given = filepath.Join(c.Dir(), "server")
	}
	return filepath.Abs(given)
}

func readRun(dir string) (runInfo, error) {
	var run runInfo
	data, err := os.ReadFile(filepath.Join(dir, runFile))
	if err != nil {
		return run, err
	}
	return run, json.Unmarshal(data, &run)
}

func writeRun(dir string, run runInfo) error {
	data, err := json.Marshal(run)
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(dir, runFile), data)
}

// keepLine leaves a file that says so already alone, and never one that is
// empty because the disk is full.
func keepLine(path, line string) error {
	if kept, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(kept)) == line {
		return nil
	}
	return replaceFile(path, []byte(line+"\n"))
}

func replaceFile(path string, data []byte) error {
	f, err := privatefile.CreateTemp(path)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// running finds the server of a data folder. What run.json says counts only if
// the address answers as that very run: the file may be left over, and the
// port or the process number taken by something else since.
func running(ctx context.Context, dir string) (runInfo, bool) {
	run, err := readRun(dir)
	if err != nil || run.Instance == "" || !onThisComputer(run.URL) {
		return run, false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, run.URL+"/v1/me", nil)
	if err != nil {
		return run, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return run, false
	}
	resp.Body.Close()
	return run, resp.Header.Get(server.InstanceHeader) == run.Instance
}
