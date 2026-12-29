package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mcp"
	"github.com/bonito-labs/drive/internal/mcp/evals"
	"github.com/bonito-labs/drive/internal/mount"
	"github.com/bonito-labs/drive/internal/server"
)

// result is one line of the results file.
type result struct {
	Time      time.Time `json:"time"`
	Agent     string    `json:"agent"`
	Model     string    `json:"model"`
	Served    []string  `json:"served,omitempty"` // the models that answered, when the client says
	Way       string    `json:"way"`
	Task      string    `json:"task"`
	Run       int       `json:"run"`
	OK        bool      `json:"ok"`
	Why       string    `json:"why,omitempty"`
	Blocked   bool      `json:"blocked,omitempty"` // a sign-in or a limit stopped the agent
	Meanwhile bool      `json:"meanwhile,omitempty"`
	Turns     int       `json:"turns,omitempty"` // codex does not say
	Calls     []toolUse `json:"calls"`
	Input     int       `json:"input_tokens"` // not from the cache
	Cached    int       `json:"cached_tokens"`
	Output    int       `json:"output_tokens"`
	Cost      float64   `json:"cost_usd,omitempty"`
	Seconds   float64   `json:"seconds"`
}

// drive is the server of one run.
type drive struct {
	url   string
	world *evals.World
	token func(label string) (string, error)
	close func()
}

func start(ctx context.Context, data string, task evals.Task) (*drive, error) {
	s, err := server.New(server.Config{Data: data, Name: "eval", MCP: mcp.Handler})
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.Close()
		return nil, err
	}
	web := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go web.Serve(l)
	d := &drive{url: "http://" + l.Addr().String(), close: func() { web.Close(); s.Close() }}
	err = func() error {
		made, err := s.Store.Setup(ctx, "Ada", "laptop")
		if err != nil {
			return err
		}
		owner, err := s.Account(made.Secret)
		if err != nil {
			return err
		}
		info, err := owner.CreateDrive(ctx, "team")
		if err != nil {
			return err
		}
		d.token = func(label string) (string, error) {
			t, err := owner.CreateToken(ctx, api.TokenRequest{Label: label, Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Write: true}}})
			return t.Secret, err
		}
		ada, err := owner.Open(ctx, info.ID)
		if err != nil {
			return err
		}
		// Bo is a person, not a token of Ada's, or "who" has two right answers.
		inviter, err := s.Store.Account(made.Secret, "")
		if err != nil {
			return err
		}
		invite, err := inviter.CreateInvite(ctx, info.ID, api.Editor, time.Hour)
		if err != nil {
			return err
		}
		_, joined, err := s.Store.Join(ctx, invite.URL, nil, "Bo", "laptop")
		if err != nil {
			return err
		}
		other, err := s.Account(joined.Secret)
		if err != nil {
			return err
		}
		bo, err := other.Open(ctx, info.ID)
		if err != nil {
			return err
		}
		d.world, err = evals.NewWorld(ctx, task, ada, bo)
		return err
	}()
	if err != nil {
		d.close()
		return nil, err
	}
	return d, nil
}

// one does one run of one task. What goes wrong with the runner itself is told
// in the result like any other failure.
func one(ctx context.Context, c config, task evals.Task, n int) (r result) {
	r = result{Time: time.Now().UTC(), Agent: c.agent, Model: c.model, Way: c.way, Task: task.Name, Run: n, Calls: []toolUse{}}
	began := time.Now()
	defer func() { r.Seconds = time.Since(began).Seconds() }()
	if err := attempt(ctx, c, task, n, &r); err != nil {
		r.OK = false
		r.Why = join(r.Why, "runner: "+err.Error())
	}
	return r
}

func join(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "; " + b
}

func attempt(ctx context.Context, c config, task evals.Task, n int, r *result) (failed error) {
	root, err := os.MkdirTemp("", "run-")
	if err != nil {
		return err
	}
	defer func() {
		if on, _ := mount.Mounted(filepath.Join(root, "work", "drive")); on {
			failed = errors.Join(failed, fmt.Errorf("%s is still mounted and was left", root))
			return
		}
		failed = errors.Join(failed, os.RemoveAll(root))
	}()
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return err
	}
	name := "drive"
	if c.way == "mcp" {
		name = "empty"
	}
	work, tmp := filepath.Join(root, "work", name), filepath.Join(root, "tmp")
	for _, dir := range []string{work, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	d, err := start(ctx, filepath.Join(root, "data"), task)
	if err != nil {
		return err
	}
	defer d.close()

	prompts := []string{task.Prompt}
	if task.Other != "" {
		prompts = append(prompts, task.Other)
	}
	var secrets, tokens []string
	for i := range prompts {
		token, err := d.token([]string{"Agent", "Other agent"}[i])
		if err != nil {
			return err
		}
		tokens = append(tokens, token)
		secrets = append(secrets, token)
	}

	var unmount func() error
	switch c.way {
	case "files":
		if err := d.world.Export(work); err != nil {
			return err
		}
	case "mount":
		if unmount, err = mountDrive(ctx, c.bin, root, work, d.url, tokens[0]); err != nil {
			return err
		}
		defer func() {
			if unmount != nil {
				failed = errors.Join(failed, unmount())
			}
		}()
	}

	var once sync.Once
	var mirrored error
	trigger := func(use toolUse, input string) {
		if task.Meanwhile == nil || !strings.Contains(input, filepath.Base(task.Trigger)) {
			return
		}
		once.Do(func() {
			r.Meanwhile = true
			if c.way == "files" {
				mirrored = d.world.Mirror(work, task.Meanwhile)
			} else {
				task.Meanwhile(d.world)
			}
		})
	}

	limit, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	said := make([]*transcript, len(prompts))
	var wg sync.WaitGroup
	for i, prompt := range prompts {
		if c.way == "mcp" {
			prompt += "\nUse the bonito tools."
		} else {
			prompt += "\nThe drive is this folder."
		}
		job := job{agent: c.agent, program: c.program, model: c.model, way: c.way, work: work, tmp: tmp,
			settings: filepath.Join(root, fmt.Sprintf("agent-%d", i+1)), url: d.url + "/mcp", token: tokens[i], prompt: prompt}
		if c.way == "mount" {
			if job.about, err = connected(ctx, c, job); err != nil {
				return err
			}
		}
		if c.keep != "" {
			job.keep = filepath.Join(c.keep, fmt.Sprintf("%s-%s-%s-%d", c.agent, c.way, task.Name, n))
			if i > 0 {
				job.keep += "-other"
			}
		}
		wg.Go(func() { said[i] = runAgent(limit, job, secrets, trigger) })
	}
	wg.Wait()
	if errors.Is(limit.Err(), context.DeadlineExceeded) {
		r.Why = fmt.Sprintf("time limit of %s", c.timeout)
	}
	for i, t := range said {
		for _, u := range t.calls {
			u.Agent = i
			r.Calls = append(r.Calls, u)
		}
		for _, m := range t.served {
			if !slices.Contains(r.Served, m) {
				r.Served = append(r.Served, m)
			}
		}
		r.Turns += t.turns
		r.Input += t.input
		r.Cached += t.cached
		r.Output += t.output
		r.Cost += t.cost
		if t.failure != "" {
			r.Why = join(r.Why, "agent: "+t.failure)
			r.Blocked = r.Blocked || unavailable(t.failure)
		}
	}
	if mirrored != nil {
		return mirrored
	}
	if unmount != nil {
		err := unmount()
		unmount = nil
		if err != nil {
			return err
		}
	}
	if r.Blocked || ctx.Err() != nil {
		return nil
	}
	w := d.world
	if c.way == "files" {
		// A drive that never saw the agent, given what it left behind.
		fresh, err := start(ctx, filepath.Join(root, "graded"), task)
		if err != nil {
			return err
		}
		defer fresh.close()
		w = fresh.world
		w.Plain = true
		if r.Meanwhile {
			task.Meanwhile(w)
		}
		if err := w.Import(work); err != nil {
			return err
		}
	}
	grade := w.Grade(task)
	switch {
	case task.Meanwhile != nil && !r.Meanwhile:
		r.Why = join(r.Why, "the change by someone else never happened: no call named "+task.Trigger)
	case grade != nil:
		r.Why = join(redact(grade.Error(), secrets), r.Why)
	default:
		r.OK = true
	}
	return nil
}

// connected gives the agent what a user has: the bonito command, and what
// "bonito connect" writes in a home of its own. It returns what the skill says
// it is for.
func connected(ctx context.Context, c config, j job) (string, error) {
	bin, home := filepath.Join(j.settings, "bin"), filepath.Join(j.settings, "home")
	if err := errors.Join(os.MkdirAll(bin, 0o700), os.MkdirAll(home, 0o700), os.Symlink(c.bin, filepath.Join(bin, "bonito"))); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin, "connect", c.agent, "--yes", "--url", strings.TrimSuffix(j.url, "/mcp"), "--token", j.token)
	cmd.Env, cmd.Dir = []string{"HOME=" + home, "BONITO_HOME=" + filepath.Join(home, "bonito"), "TMPDIR=" + j.tmp, "PATH=" + os.Getenv("PATH")}, home
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("connect: %w: %s", err, redact(strings.TrimSpace(string(out)), []string{j.token}))
	}
	folder := map[string]string{"claude": ".claude", "codex": ".agents"}[c.agent]
	skill, err := os.ReadFile(filepath.Join(home, folder, "skills", "bonito", "SKILL.md"))
	if err != nil {
		return "", err
	}
	_, about, _ := strings.Cut(string(skill), "\ndescription: ")
	about, _, _ = strings.Cut(about, "\n")
	return about, nil
}

// mountDrive shows the drive in folder with the agent's token. The bonito
// process gets a home of its own.
func mountDrive(ctx context.Context, bin, root, folder, url, token string) (func() error, error) {
	home := filepath.Join(root, "home")
	env := []string{"HOME=" + home, "BONITO_HOME=" + filepath.Join(home, "bonito"), "BONITO_URL=" + url, "BONITO_TOKEN=" + token,
		"TMPDIR=" + filepath.Join(root, "tmp"), "PATH=" + os.Getenv("PATH")}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	bonito := func(ctx context.Context, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env, cmd.Dir = env, root
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return redact(strings.TrimSpace(out.String()), []string{token}), err
	}
	unmount := func() error {
		ctx := context.WithoutCancel(ctx)
		out, err := bonito(ctx, "unmount", folder)
		if err != nil {
			out, err = bonito(ctx, "unmount", "--force", folder)
		}
		on, checked := mount.Mounted(folder)
		if checked == nil && on {
			checked = mount.Detach(ctx, folder, true)
		}
		if err != nil {
			return fmt.Errorf("unmount: %w: %s", err, out)
		}
		if strings.Contains(out, "Not sent yet") {
			return errors.New("unmount: " + out)
		}
		return checked
	}
	if out, err := bonito(ctx, "mount", "team", folder); err != nil {
		return nil, errors.Join(fmt.Errorf("mount: %w: %s", err, out), unmount())
	}
	if on, err := mount.Mounted(folder); err != nil || !on {
		return nil, errors.Join(fmt.Errorf("mount: %s is not mounted", folder), err, unmount())
	}
	return unmount, nil
}

// Claude Code names the limit between "hit your" and "limit": session, weekly, Opus.
var namedLimit = regexp.MustCompile(`hit your [^.\n]{0,40}limit|spend limit`)

func unavailable(failure string) bool {
	f := strings.ToLower(failure)
	return namedLimit.MatchString(f) || slices.ContainsFunc([]string{"rate limit", "rate_limit", "usage limit", "quota", "not logged in", "/login", "401 unauthorized", "credit balance", "sign in"},
		func(s string) bool { return strings.Contains(f, s) })
}
