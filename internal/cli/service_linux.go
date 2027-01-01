package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/server"
)

const (
	unitPath    = "/etc/systemd/system/bonito.service"
	unitMark    = "# Written by bonito up --domain. Running that again replaces this file."
	serviceHome = "/var/lib/bonito"
	installPath = "/usr/local/bin/bonito"
	serviceWait = 30 * time.Second
	issueWait   = 90 * time.Second
)

// What sudo finds without a path, and the service user can read.
var programFolders = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// managed reports whether this computer's server is the service up --domain made.
func managed() bool {
	unit, err := os.ReadFile(unitPath)
	return err == nil && bytes.HasPrefix(unit, []byte(unitMark))
}

// serviceUp sets up or updates the service. It reports false when up should go
// on as it does without one.
func serviceUp(ctx context.Context, env Env, o upOptions) (bool, error) {
	mine := managed()
	switch {
	case o.domain == "" && (!mine || os.Geteuid() != 0 || o.data != ""):
		return false, nil
	case o.domain == server.NoDomain && !mine:
		return false, nil
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return true, fmt.Errorf("This computer has no systemd, so bonito cannot set up a service. Run bonito serve --domain %s under your own process supervisor, as a user that may use ports 80 and 443.", o.domain)
	}
	exe, err := os.Executable()
	if err != nil {
		return true, err
	}
	installed := slices.Contains(programFolders, filepath.Dir(exe))
	if os.Geteuid() != 0 {
		program := "bonito"
		if !installed {
			program = quote(exe)
		}
		return true, fmt.Errorf("A server for a domain is set up by root. Run: sudo %s up --domain %s", program, o.domain)
	}
	old, err := os.ReadFile(unitPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return true, err
	}
	if err == nil && !mine {
		return true, fmt.Errorf("%s is there and bonito up did not write it. Stop that service, move the file and its data away, then run this again.", unitPath)
	}
	if o.data != "" || o.listen != "" {
		return true, Usagef("the service keeps its data in %s and picks its own local address, so leave --data and --listen out.", serviceHome)
	}
	domain := o.domain
	if m := regexp.MustCompile(`(?m) serve --domain (\S+)`).FindSubmatch(old); domain == "" && m != nil {
		domain = string(m[1])
	}
	if domain == "" {
		return true, errors.New("The service names no domain. Run sudo bonito up --domain D.")
	}

	uid, gid, err := serviceAccount(ctx)
	if err != nil {
		return true, err
	}
	if !installed {
		if err := install(exe, installPath); err != nil {
			return true, fmt.Errorf("Cannot copy the program to %s: %w", installPath, err)
		}
		exe = installPath
	}
	if err := serviceFolder(uid, gid, o.name); err != nil {
		return true, err
	}
	data := filepath.Join(serviceHome, "server")
	os.Remove(filepath.Join(data, "acme", "problem"))

	environment := []string{"BONITO_HOME=" + serviceHome, "HOME=" + serviceHome}
	for _, name := range []string{"BONITO_ACME_URL", "BONITO_ACME_CA"} {
		value := env.Getenv(name)
		if m := regexp.MustCompile(`"` + name + `=([^"]*)"`).FindSubmatch(old); value == "" && m != nil {
			value = string(m[1])
		}
		if value != "" {
			environment = append(environment, name+"="+value)
		}
	}
	args := []string{exe, "serve", "--domain", domain}
	if o.drive != "" {
		args = append(args, "--drive", o.drive)
	}
	if err := writeFileAtOnce(unitPath, []byte(unit(args, environment)), 0o644); err != nil {
		return true, err
	}
	for _, step := range [][]string{{"daemon-reload"}, {"enable", "bonito.service"}, {"restart", "bonito.service"}} {
		if out, err := withoutKeys(exec.CommandContext(ctx, "systemctl", step...)).CombinedOutput(); err != nil {
			return true, fmt.Errorf("systemctl %s failed: %s", step[0], cleanLines(strings.TrimSpace(string(out))))
		}
	}

	run, err := serviceRunning(ctx, env, data)
	if err != nil {
		return true, err
	}
	result := upResult{Started: true, URL: run.URL, Data: data}
	if domain != server.NoDomain {
		result.Domain = domain
		for deadline := time.Now().Add(issueWait); !server.HasCertificate(data, domain); {
			if result.Problem = server.CertificateProblem(data); result.Problem != "" {
				break
			}
			if time.Now().After(deadline) {
				result.Problem = "The certificate has not arrived yet. journalctl -u bonito shows how it goes."
				break
			}
			select {
			case <-ctx.Done():
				return true, ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		}
	}

	home := env
	home.Getenv = serviceEnv(env)
	restored := filepath.Join(data, signInFile)
	_, notRestored := os.Stat(restored)
	saved, account, err := accountHere(ctx, home, data, run.URL)
	if notRestored == nil {
		// A sign-in made as root must stay the service's to read.
		root, rootErr := os.OpenRoot(serviceHome)
		if rootErr != nil {
			return true, errors.Join(err, rootErr)
		}
		err = errors.Join(err, giveTo(root, uid, gid), root.Close())
	}
	if err != nil {
		return true, err
	}
	drives, err := account.Drives(ctx)
	if err != nil {
		return true, err
	}
	result.Server = saved.Name
	if len(drives) > 0 {
		result.Drive = drives[0].Name
	}
	link, err := client.SignInLink(ctx, clientConfig(saved), myTTL)
	if err != nil {
		return true, err
	}
	if result.Command, err = joinCommand(link.URL, "signin"); err != nil {
		return true, err
	}

	if o.asJSON {
		return true, printJSON(env.Stdout, result)
	}
	if result.Domain == "" {
		fmt.Fprintln(env.Stderr, "The server runs as the service bonito, without a domain. It starts again after a restart.")
		return true, nil
	}
	fmt.Fprintf(env.Stderr, "Bonito runs as the service bonito at https://%s. It starts again after a restart.\n", domain)
	if result.Problem != "" {
		fmt.Fprintf(env.Stderr, "\nNot ready: %s\nThe server keeps trying.\n", clean(result.Problem))
	}
	fmt.Fprintf(env.Stderr, "\nPaste this on your own computer, which needs bonito too, to be signed in there as the owner.\nIt works once, for %s. For a new one: sudo bonito invite --me\n\n", span(time.Until(link.Expires)+time.Minute))
	fmt.Fprintln(env.Stdout, result.Command)
	return true, nil
}

func unit(args, environment []string) string {
	quoted := func(values []string) string {
		out := make([]string, len(values))
		for i, v := range values {
			// The domain stays bare, to be read back on the next run.
			if out[i] = v; i > 0 && !strings.ContainsAny(v, " \t\"'\\%$;=") {
				continue
			}
			out[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`, "\n", " ").Replace(v) + `"`
		}
		return strings.Join(out, " ")
	}
	return unitMark + `
[Unit]
Description=Bonito Drive server
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStart=` + quoted(args) + `
Restart=always
RestartSec=5
User=` + serviceUser + `
Group=` + serviceUser + `
StateDirectory=bonito
StateDirectoryMode=0700
Environment=` + quoted(environment) + `
UMask=0077
LimitNOFILE=65536
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectClock=yes
ProtectControlGroups=yes
ProtectHostname=yes
ProtectKernelLogs=yes
ProtectKernelModules=yes
ProtectKernelTunables=yes
ProtectProc=invisible
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources
SystemCallErrorNumber=EPERM

[Install]
WantedBy=multi-user.target
`
}

// serviceAccount finds the service's user, making it the first time.
func serviceAccount(ctx context.Context) (uid, gid int, err error) {
	u, err := user.Lookup(serviceUser)
	if err != nil {
		group := "--user-group"
		if _, err := user.LookupGroup(serviceUser); err == nil {
			group = "--gid=" + serviceUser
		}
		out, err := withoutKeys(exec.CommandContext(ctx, "useradd", "--system", group, "--home-dir", serviceHome, "--shell", "/usr/sbin/nologin", serviceUser)).CombinedOutput()
		if err != nil {
			return 0, 0, fmt.Errorf("Cannot make the user %s: %v %s", serviceUser, err, cleanLines(strings.TrimSpace(string(out))))
		}
		if u, err = user.Lookup(serviceUser); err != nil {
			return 0, 0, err
		}
	}
	if uid, err = strconv.Atoi(u.Uid); err != nil {
		return 0, 0, err
	}
	gid, err = strconv.Atoi(u.Gid)
	if err == nil && uid == 0 {
		err = fmt.Errorf("The user %s is root under another name. Remove it, then run this again.", serviceUser)
	}
	return uid, gid, err
}

func serviceFolder(uid, gid int, name string) error {
	if info, err := os.Lstat(serviceHome); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s is a link, left by another service. Move its data away and remove the link, then run this again.", serviceHome)
	}
	if err := os.MkdirAll(filepath.Join(serviceHome, "server"), 0o700); err != nil {
		return err
	}
	// The service user can put links in its folder, which root must not follow.
	root, err := os.OpenRoot(serviceHome)
	if err != nil {
		return err
	}
	defer root.Close()
	if name != "" {
		if err := root.WriteFile("server/name", []byte(name+"\n"), 0o600); err != nil {
			return err
		}
	}
	if err := os.Chmod(serviceHome, 0o700); err != nil {
		return err
	}
	return giveTo(root, uid, gid)
}

func giveTo(root *os.Root, uid, gid int) error {
	return fs.WalkDir(root.FS(), ".", func(path string, _ fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := root.Lchown(path, uid, gid); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

func install(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	return writeFileAtOnce(to, data, 0o755)
}

func writeFileAtOnce(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func serviceRunning(ctx context.Context, env Env, data string) (runInfo, error) {
	for deadline := time.Now().Add(serviceWait); ; {
		if run, ok := running(ctx, data); ok {
			return run, nil
		}
		if time.Now().After(deadline) {
			out, _ := withoutKeys(exec.CommandContext(ctx, "journalctl", "-u", "bonito", "-n", "12", "--no-pager", "-o", "cat")).CombinedOutput()
			fmt.Fprintln(env.Stderr, cleanLines(strings.TrimSpace(string(out))))
			return runInfo{}, errors.New("The service did not start. The lines above are from journalctl -u bonito.")
		}
		select {
		case <-ctx.Done():
			return runInfo{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func serviceDown(ctx context.Context, env Env, data string) (bool, error) {
	if data != "" || !managed() {
		return false, nil
	}
	if os.Geteuid() != 0 {
		if dir, err := dataFolder(env, ""); err == nil {
			if _, ok := running(ctx, dir); ok {
				return false, nil
			}
		}
		return true, errors.New("The server of this computer runs as a service. Run sudo bonito down.")
	}
	if out, err := withoutKeys(exec.CommandContext(ctx, "systemctl", "disable", "--now", "bonito.service")).CombinedOutput(); err != nil {
		return true, fmt.Errorf("systemctl could not stop the service: %s", cleanLines(strings.TrimSpace(string(out))))
	}
	fmt.Fprintf(env.Stdout, "Stopped the server and its start at boot. The files stay in %s. Start it again with sudo bonito up.\n", serviceHome)
	return true, nil
}

func serviceEnv(env Env) func(string) string {
	return func(name string) string {
		if name == "BONITO_HOME" {
			return serviceHome
		}
		return env.Getenv(name)
	}
}

// asService lets root use the service's server: it works in the service's folder
// and, so that no file there becomes root's, as the service's user. Backup and
// restore reach outside that folder, so they stay root and hand the files back.
func asService(command string, env Env) (Env, func() error, error) {
	nothing := func() error { return nil }
	first, _, _ := strings.Cut(command, " ")
	switch first {
	case "relay", "relay-service", "relay-connect", "up", "down", "serve", "join", "login", "logout", "connect", "disconnect", "mcp", "mount", "unmount", "open", "health", "version":
		return env, nothing, nil
	}
	if os.Geteuid() != 0 || env.Getenv("BONITO_HOME") != "" || env.Getenv("BONITO_URL") != "" || !managed() {
		return env, nothing, nil
	}
	u, err := user.Lookup(serviceUser)
	if err != nil {
		return env, nothing, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return env, nothing, err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return env, nothing, err
	}
	env.Getenv = serviceEnv(env)
	if command == "admin backup" || command == "admin restore" {
		return env, func() error {
			root, err := os.OpenRoot(serviceHome)
			if err != nil {
				return err
			}
			defer root.Close()
			return giveTo(root, uid, gid)
		}, nil
	}
	if err := errors.Join(syscall.Setgroups([]int{gid}), syscall.Setgid(gid), syscall.Setuid(uid)); err != nil {
		return env, nothing, fmt.Errorf("Cannot act as the user %s: %w", serviceUser, err)
	}
	return env, nothing, nil
}
