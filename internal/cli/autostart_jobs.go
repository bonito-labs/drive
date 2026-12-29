package cli

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// printableJob refuses what no job file can hold.
func printableJob(j jobSpec) error {
	values := []string{j.Program, j.Log}
	for _, e := range j.Env {
		values = append(values, e[1])
	}
	for _, v := range values {
		if strings.ContainsFunc(v, unicode.IsControl) {
			return fmt.Errorf("Cannot start at login with a line break or another control character in a path: %q.", v)
		}
	}
	return nil
}

// writeJob writes the job file and says whether it was another one before.
func writeJob(path string, data []byte) (changed bool, err error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, writeFileWhole(path, data, 0o644)
}

func removeJob(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func toolFailed(what string, out []byte, err error) error {
	said := strings.TrimSpace(string(out))
	if said == "" {
		said = err.Error()
	}
	return fmt.Errorf("%s failed: %s", what, cleanLines(said))
}

// launchd is a user agent of macOS.
type launchd struct {
	name, home string
	uid        int
}

func (l *launchd) file() string {
	return filepath.Join(l.home, "Library", "LaunchAgents", l.name+".plist")
}

func (l *launchd) domain() string               { return "gui/" + strconv.Itoa(l.uid) }
func (l *launchd) target() string               { return l.domain() + "/" + l.name }
func (l *launchd) usable(context.Context) error { return nil }
func (l *launchd) note(context.Context) string  { return "" }
func (l *launchd) loaded(ctx context.Context) bool {
	_, err := runTool(ctx, "launchctl", "print", l.target())
	return err == nil
}

func (l *launchd) plist(j jobSpec) []byte {
	var b bytes.Buffer
	text := func(s string) string {
		var out bytes.Buffer
		_ = xml.EscapeText(&out, []byte(s))
		return out.String()
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	fmt.Fprintf(&b, "\t<key>Label</key>\n\t<string>%s</string>\n", text(l.name))
	fmt.Fprintf(&b, "\t<key>ProgramArguments</key>\n\t<array>\n\t\t<string>%s</string>\n\t\t<string>%s</string>\n\t</array>\n", text(j.Program), atLoginName)
	b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
	for _, e := range j.Env {
		fmt.Fprintf(&b, "\t\t<key>%s</key>\n\t\t<string>%s</string>\n", text(e[0]), text(e[1]))
	}
	b.WriteString("\t</dict>\n\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("\t<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	for _, key := range []string{"StandardOutPath", "StandardErrorPath"} {
		fmt.Fprintf(&b, "\t<key>%s</key>\n\t<string>%s</string>\n", key, text(j.Log))
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

func (l *launchd) install(ctx context.Context, j jobSpec) error {
	if err := printableJob(j); err != nil {
		return err
	}
	changed, err := writeJob(l.file(), l.plist(j))
	if err != nil {
		return err
	}
	if l.loaded(ctx) {
		if !changed {
			_, _ = runTool(ctx, "launchctl", "kickstart", l.target())
			return nil
		}
		if err := l.bootout(ctx); err != nil {
			return err
		}
	}
	var out []byte
	for try := range 20 {
		if out, err = runTool(ctx, "launchctl", "bootstrap", l.domain(), l.file()); err == nil {
			return nil
		}
		// The person may have switched it off in System Settings.
		if try == 1 {
			_, _ = runTool(ctx, "launchctl", "enable", l.target())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return toolFailed("launchctl bootstrap", out, err)
}

// bootout unloads the job and waits until launchd has let go of it.
func (l *launchd) bootout(ctx context.Context) error {
	out, err := runTool(ctx, "launchctl", "bootout", l.target())
	for range 100 {
		if !l.loaded(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err == nil {
		err = errors.New("it is still loaded")
	}
	return toolFailed("launchctl bootout", out, err)
}

func (l *launchd) remove(ctx context.Context) error {
	if err := removeJob(l.file()); err != nil {
		return err
	}
	if !l.loaded(ctx) {
		return nil
	}
	return l.bootout(ctx)
}

// systemd is a unit of the person's own systemd.
type systemd struct {
	name, folder string
	uid          int
}

func (s *systemd) unitName() string { return s.name + ".service" }
func (s *systemd) file() string     { return filepath.Join(s.folder, s.unitName()) }

func (s *systemd) usable(ctx context.Context) error {
	if _, err := runTool(ctx, "systemctl", "--user", "show-environment"); err != nil {
		return errors.New("This computer has no systemd for your account, so Bonito cannot start by itself. Add bonito up to what your desktop or shell runs at login.")
	}
	return nil
}

func (s *systemd) note(ctx context.Context) string {
	out, err := runTool(ctx, "loginctl", "show-user", strconv.Itoa(s.uid), "--property=Linger")
	if err != nil || strings.TrimSpace(string(out)) != "Linger=no" {
		return ""
	}
	return "To have it run after a restart without you logging in: loginctl enable-linger"
}

func (s *systemd) unit(j jobSpec) []byte {
	// A % starts a specifier everywhere, a $ a variable only in ExecStart.
	quoted := func(v string, command bool) string {
		pairs := []string{`\`, `\\`, `"`, `\"`, `%`, `%%`}
		if command {
			pairs = append(pairs, `$`, `$$`)
		}
		return `"` + strings.NewReplacer(pairs...).Replace(v) + `"`
	}
	var b strings.Builder
	b.WriteString("# Written by bonito. bonito up --no-login removes it.\n[Unit]\nDescription=Bonito Drive at login\nStartLimitIntervalSec=0\n\n[Service]\nType=simple\n")
	// systemd refuses a program whose path has a quote, a backslash or a $, but
	// passes such a path on as an argument.
	run := quoted(j.Program, true)
	if strings.ContainsAny(j.Program, `"'\$`) {
		run = `/bin/sh -c "exec \"$$0\" \"$$@\"" ` + run
	}
	fmt.Fprintf(&b, "ExecStart=%s %s\n", run, atLoginName)
	for _, e := range j.Env {
		fmt.Fprintf(&b, "Environment=%s\n", quoted(e[0]+"="+e[1], false))
	}
	log := "append:" + strings.ReplaceAll(j.Log, "%", "%%")
	fmt.Fprintf(&b, "StandardOutput=%s\nStandardError=%s\n", log, log)
	// The server and the mounts outlive the watcher when the job is taken away;
	// at the end of a session the watcher stops them itself.
	b.WriteString("Restart=on-failure\nRestartSec=5\nKillMode=process\nTimeoutStopSec=60\n\n[Install]\nWantedBy=default.target\n")
	return []byte(b.String())
}

func (s *systemd) ctl(ctx context.Context, args ...string) error {
	if out, err := runTool(ctx, "systemctl", append([]string{"--user"}, args...)...); err != nil {
		return toolFailed("systemctl --user "+args[0], out, err)
	}
	return nil
}

func (s *systemd) install(ctx context.Context, j jobSpec) error {
	if err := printableJob(j); err != nil {
		return err
	}
	changed, err := writeJob(s.file(), s.unit(j))
	if err != nil {
		return err
	}
	if changed {
		if err := s.ctl(ctx, "daemon-reload"); err != nil {
			return err
		}
	}
	if err := s.ctl(ctx, "enable", s.unitName()); err != nil {
		return err
	}
	// A watcher that runs is left alone: a restart would stop the server.
	return s.ctl(ctx, "start", s.unitName())
}

func (s *systemd) remove(ctx context.Context) error {
	if _, err := os.Stat(s.file()); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	err := s.ctl(ctx, "disable", s.unitName())
	if err := removeJob(s.file()); err != nil {
		return err
	}
	return errors.Join(err, s.ctl(ctx, "daemon-reload"))
}
