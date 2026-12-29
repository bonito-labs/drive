package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

// Every command is a process of its own, and an agent can start its MCP server
// again, so what an agent session has read is kept in a file.

const (
	readsLife    = 7 * 24 * time.Hour
	maxReadsFile = 256 << 10
)

// readLog is where the reads of one session on one drive are.
type readLog struct {
	path   string // empty when nothing is kept
	from   string // for a draft, the same for the drive it was made of
	forked int64  // up to here both have the same versions
}

// readLogOf keeps apart what differs in session, token or drive: an agent that
// another one started has the same session name, and a version of a file in a
// draft can have the number of another one on the drive.
func readLogOf(ctx context.Context, env Env, agent string, d api.Drive) (l readLog) {
	name := session(env)
	if name == "" {
		return l
	}
	c, err := config.Load(savedOnly(env))
	if err != nil || c.Dir() == "" {
		return l
	}
	token, err := agentToken(env, agent)
	if err != nil {
		return l
	}
	info, err := d.Info(ctx)
	if err != nil {
		return l
	}
	file := func(drive string) string {
		sum := sha256.Sum256([]byte(strings.Join([]string{name, tokenSum(token), drive, info.Epoch}, "\x00")))
		return filepath.Join(c.Dir(), "reads", hex.EncodeToString(sum[:16]))
	}
	l.path = file(info.ID)
	if info.Draft != "" {
		l.from, l.forked = file(info.Draft), info.Forked
	}
	return l
}

// agentToken is the token of the agent that is served, or else of the one that
// runs this command. It is empty for a person.
func agentToken(env Env, agent string) (string, error) {
	if agent != "" {
		c, err := config.Load(savedOnly(env))
		if err != nil {
			return "", err
		}
		a, err := loadAccess(c, agent)
		return a.Server.Token, err
	}
	if token := env.Getenv("BONITO_TOKEN"); token != "" {
		return token, nil
	}
	_, a, _, err := connectedAgent(env)
	return a.Server.Token, err
}

func (c *fileCall) readLog(ctx context.Context, d api.Drive) readLog {
	if c.reads == nil {
		l := readLogOf(ctx, c.env, "", d)
		c.reads = &l
	}
	return *c.reads
}

// saw remembers that this session has read versions of files. A read that
// cannot be remembered is no reason to fail.
func (c *fileCall) saw(ctx context.Context, d api.Drive, reads ...api.Read) {
	if len(reads) > 0 {
		keepReads(c.readLog(ctx, d).path, reads...)
	}
}

// sources are the files this session has read, each in the newest version it read.
func (c *fileCall) sources(ctx context.Context, d api.Drive) []api.Read {
	return c.readLog(ctx, d).all()
}

func (l readLog) all() []api.Read {
	reads := append(keptReads(l.from, l.forked), keptReads(l.path, math.MaxInt64)...)
	return reads[max(0, len(reads)-api.MaxReads):]
}

func keepReads(path string, reads ...api.Read) {
	if path == "" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		dir := filepath.Dir(path)
		if os.MkdirAll(dir, 0o700) != nil {
			return
		}
		old, _ := os.ReadDir(dir)
		for _, f := range old {
			if info, err := f.Info(); err == nil && time.Since(info.ModTime()) > readsLife {
				os.Remove(filepath.Join(dir, f.Name()))
			}
		}
	} else if info.Size() > maxReadsFile {
		var text strings.Builder
		for _, r := range keptReads(path, math.MaxInt64) {
			fmt.Fprintf(&text, "%s %d\n", r.ID, r.Rev)
		}
		// Another process may be reading it, and this one may be stopped.
		short, err := os.CreateTemp(filepath.Dir(path), ".new-*")
		if err != nil {
			return
		}
		defer os.Remove(short.Name())
		_, err = io.WriteString(short, text.String())
		if errors.Join(err, short.Close()) != nil || os.Rename(short.Name(), path) != nil {
			return
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	var lines strings.Builder
	for _, r := range reads {
		fmt.Fprintf(&lines, "%s %d\n", r.ID, r.Rev)
	}
	io.WriteString(f, lines.String())
}

// keptReads gives each file once, in the newest version up to last.
func keptReads(path string, last int64) []api.Read {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var reads []api.Read
	at := map[string]int{}
	for _, line := range slices.Backward(strings.Split(string(data), "\n")) {
		var r api.Read
		id, rev, _ := strings.Cut(line, " ")
		if r.ID = id; id == "" {
			continue
		}
		if r.Rev, err = strconv.ParseInt(rev, 10, 64); err != nil || r.Rev > last {
			continue
		}
		if i, had := at[r.ID]; had {
			reads[i].Rev = max(reads[i].Rev, r.Rev)
		} else if len(reads) < api.MaxReads {
			at[r.ID] = len(reads)
			reads = append(reads, r)
		}
	}
	slices.Reverse(reads)
	return reads
}
