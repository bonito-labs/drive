package cli

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

func init() {
	register(Command{Name: atLoginName, Summary: "Bring back what ran before", Hidden: true, Run: atLogin})
}

var (
	lookEvery    = time.Second
	longestPause = 5 * time.Minute
)

// A server that runs for less than this and stops is started again more slowly.
const settled = 10 * time.Second

func nextPause(p time.Duration) time.Duration {
	return min(max(2*p, 2*time.Second), longestPause)
}

// atLogin is the login job. It mounts what was mounted, keeps the server up
// until bonito down, and ends when the job is taken away.
func atLogin(ctx context.Context, env Env, args []string) error {
	fs := flags(atLoginName)
	if _, ok, err := parse(env, fs, args, atLoginName, 0); !ok {
		return err
	}
	dir, err := configDir(env)
	if err != nil {
		return err
	}
	if !readAutostart(dir).on() {
		return nil
	}
	// A new login: what bonito down said no longer holds.
	if err := changeAutostart(dir, func(s *autostart) { s.Down, s.Today = s.Down && s.Today, false }); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logger := log.New(env.Stderr, "start at login: ", log.LstdFlags)

	work, cancel := context.WithCancel(ctx)
	var mounts sync.WaitGroup
	defer mounts.Wait()
	defer cancel()

	var server keeperOfServer
	first := true
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for {
		s := readAutostart(dir)
		if !s.on() {
			return nil
		}
		// An update removed this program. The job starts the one at its path.
		if _, err := os.Stat(exe); err != nil {
			return err
		}
		if s.Server != "" && !s.Down {
			server.look(work, env, logger, dir, s.Server)
		}
		if first {
			first = false
			for _, r := range mountRecords(dir) {
				if keptMount(r.state) {
					mounts.Go(func() { bringBack(work, env, logger, r) })
				}
			}
		}
		select {
		case <-ctx.Done():
			// Under systemd the server and the mounts are not ended for us.
			if runtime.GOOS == "linux" && readAutostart(dir).on() {
				endSession(dir)
			}
			return nil
		case <-tick.C:
		}
	}
}

type keeperOfServer struct {
	pause   time.Duration
	next    time.Time
	started time.Time
	silent  int
}

func (k *keeperOfServer) look(ctx context.Context, env Env, logger *log.Logger, dir, data string) {
	if time.Now().Before(k.next) {
		return
	}
	if run, ok := running(ctx, data); ok {
		k.silent = 0
		if time.Since(k.started) > settled {
			k.pause = 0
		}
		return
	} else if run.PID > 0 && processAlive(run.PID) && k.silent < 5 {
		k.silent++ // busy, or another program has the number of a server from before
		return
	}
	if _, err := os.Stat(data); err != nil {
		return
	}
	lock, err := waitLock(filepath.Join(data, "up.lock"))
	if err != nil {
		return
	}
	defer lock.Close()
	// bonito up or down may have run while this waited.
	if s := readAutostart(dir); !s.on() || s.Down || s.Server != data {
		return
	}
	if _, ok := running(ctx, data); ok {
		return
	}
	quiet := env
	quiet.Stderr = io.Discard
	if time.Since(k.started) <= settled {
		k.pause = nextPause(k.pause)
		k.next = time.Now().Add(k.pause)
	}
	k.started, k.silent = time.Now(), 0
	if _, err := start(ctx, quiet, data); err != nil {
		k.pause = nextPause(k.pause)
		k.next = time.Now().Add(k.pause)
		logger.Printf("the server did not start, trying again in %s: %s", k.pause, clean(message(err)))
	}
}

// bringBack mounts one drive, and tries again until it is there or the person
// has unmounted it. A mount needs no server, so one that is away is waited for
// by the mount itself.
func bringBack(ctx context.Context, env Env, logger *log.Logger, r mountRecord) {
	var pause time.Duration
	said := ""
	for ctx.Err() == nil && keptMount(r.state) {
		if _, ok := r.live(ctx); ok {
			return
		}
		_, err := spawnMount(ctx, env, r)
		if err == nil || ctx.Err() != nil {
			return
		}
		if why := clean(message(err)); why != said {
			said = why
			logger.Printf("%s is not back yet: %s", clean(r.Folder), why)
		}
		pause = nextPause(pause)
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// endSession asks the server and the mounts to end as a shutdown would, which
// keeps the mounts wanted.
func endSession(dir string) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var pids []int
	for _, r := range mountRecords(dir) {
		if _, ok := r.live(ctx); ok {
			pids = append(pids, r.PID)
		}
	}
	for _, pid := range pids {
		_ = stopProcess(pid)
	}
	waitGone(ctx, pids)
	if data := readAutostart(dir).Server; data != "" {
		if run, ok := running(ctx, data); ok {
			_ = stopProcess(run.PID)
			waitGone(ctx, []int{run.PID})
		}
	}
}

func waitGone(ctx context.Context, pids []int) {
	for _, pid := range pids {
		for processAlive(pid) && ctx.Err() == nil {
			time.Sleep(20 * time.Millisecond)
		}
	}
}
