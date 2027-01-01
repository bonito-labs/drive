package cli

import (
	"cmp"
	"context"
	"fmt"
	"runtime"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/server"
)

func init() {
	register(Command{Name: "status", Summary: "Show the server, sharing, drives and unsent changes", Run: status})
}

const (
	statusWait  = 3 * time.Second
	statusHolds = 3
)

type statusReport struct {
	Running bool           `json:"running"`
	AtLogin bool           `json:"at_login"`
	URL     string         `json:"url,omitempty"`
	Data    string         `json:"data,omitempty"`
	Version string         `json:"version,omitempty"`
	Sharing *shareState    `json:"sharing,omitempty"`
	Warning string         `json:"warning,omitempty"`
	Servers []statusServer `json:"servers"`
	Mounts  []statusMount  `json:"mounts"`
	Here    *server.State  `json:"here,omitempty"` // copies and moves of the server here
}

type statusServer struct {
	Name        string        `json:"name"`
	URL         string        `json:"url"`
	Fingerprint string        `json:"fingerprint,omitempty"`
	Default     bool          `json:"default,omitempty"` // commands use it when none is named
	Error       string        `json:"error,omitempty"`
	Drives      []statusDrive `json:"drives"`
}

type statusDrive struct {
	api.DriveInfo
	Waiting  []api.Hold        `json:"waiting,omitempty"`
	Steering *api.SteeringNews `json:"steering,omitempty"` // what others changed since this person last looked
}

func status(ctx context.Context, env Env, args []string) error {
	fs := flags("status")
	data := fs.String("data", "", "`FOLDER` of the server (default: the Bonito folder of this computer)")
	asJSON := fs.Bool("json", false, "print JSON, including interrupted sessions and last_known_problems for unmounted folders")
	var reviewID string
	var undo bool
	if runtime.GOOS == "darwin" {
		review := func(id string) error {
			if id == "" || reviewID != "" {
				return fmt.Errorf("supply exactly one warning ID")
			}
			reviewID = id
			return nil
		}
		fs.Func("reviewed", "dismiss one warning by its `ID` after checking your last save", review)
		fs.Func("undo-review", "restore the warning with this `ID`", func(id string) error {
			undo = true
			return review(id)
		})
	}
	if _, ok, err := parse(env, fs, args, "status [options]", 0); !ok {
		return err
	}
	dir, err := dataFolder(env, *data)
	if err != nil {
		return err
	}
	// The shell of a connected agent is told only what the agent may see.
	agent, access, c, err := connectedAgent(env)
	if err == nil && agent == "" {
		c, err = config.Load(env.Getenv)
	}
	if err != nil {
		return err
	}
	if reviewID != "" {
		if fs.NFlag() != 1 {
			return Usagef("use bonito status --reviewed ID or bonito status --undo-review ID on its own")
		}
		if env.Getenv("BONITO_TOKEN") != "" {
			return api.Errorf(api.CodeForbidden, "Review mount warnings in your own terminal without BONITO_TOKEN.")
		}
		if agent != "" {
			return noAgent(env)
		}
		return reviewMount(env.Stdout, c.Dir(), reviewID, undo)
	}
	report := statusReport{Servers: []statusServer{}}
	servers, atLoginLine := c.Servers, ""
	if agent != "" {
		servers = []config.Server{access.current(c)}
	} else {
		report.Data = dir
		atLoginLine, report.AtLogin = loginLine(env)
	}
	if run, ok := running(ctx, dir); ok && (agent == "" || run.URL == servers[0].URL) {
		report.Running, report.URL, report.Version = true, run.URL, run.Version
		if agent == "" {
			report.Here = serverState(ctx, dir, run.URL)
		}
	}
	if agent == "" && env.Getenv("BONITO_URL") != "" {
		s, _, err := c.Pick("")
		if err != nil {
			return err
		}
		s.Name = cmp.Or(s.Name, "BONITO_URL")
		servers = []config.Server{s}
	}
	picked, _, pickErr := c.Pick("")
	for _, s := range servers {
		// A follower serves nobody, so there is nothing to ask it.
		if report.Here != nil && report.Here.Role == server.Follower && s.URL == report.URL {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, statusWait)
		entry, err := look(ctx, env, s)
		if err != nil {
			entry.Error = err.Error()
			if ctx.Err() != nil {
				entry.Error = "It did not answer in time."
				if onThisComputer(s.URL) && s.URL != report.URL {
					entry.Error = "It is not running. Start it with bonito up."
				}
			}
		}
		if agent == "" && report.Running && s.URL == report.URL && err == nil {
			if state, err := serverShare(ctx, s, nil); err == nil {
				report.Sharing = &state
			}
		}
		cancel()
		entry.Default = len(servers) == 1 || pickErr == nil && s.Name == picked.Name
		report.Servers = append(report.Servers, entry)
	}
	if agent == "" && report.Running {
		report.Warning = server.RenewalProblem(dir)
	}
	report.Mounts = lookAtMounts(ctx, c, agent)
	if *asJSON {
		return printJSON(env.Stdout, report)
	}

	w := env.Stdout
	if report.Running {
		fmt.Fprintf(w, "Server: running at %s\n", clean(report.URL))
	} else if agent != "" {
		fmt.Fprintf(w, "Server: %s\n", clean(servers[0].URL))
	} else if len(report.Servers) == 0 {
		fmt.Fprintln(w, "Server: not running on this computer. Start it with bonito up.")
	} else {
		fmt.Fprintln(w, "Server: none running on this computer.")
	}
	if s := report.Sharing; s != nil {
		if s.RelayRemembered {
			fmt.Fprintln(w, "Reconnect on server start: yes. Turn off with bonito share off.")
		}
		switch {
		case s.relayPending():
			fmt.Fprintln(w, pendingRelay)
		case s.Share:
			if s.Relay {
				fmt.Fprintf(w, "Bonito relay: connected at %s\n", clean(s.URL))
			} else {
				fmt.Fprintf(w, "Shared: yes, at %s\n", clean(s.URL))
			}
			if s.Fingerprint != "" {
				fmt.Fprintf(w, "Certificate: %s\n", clean(s.Fingerprint))
			}
		case s.Fingerprint == "" && !onThisComputer(s.URL):
			fmt.Fprintf(w, "Reachable at: %s\n", clean(s.URL))
			if problem := server.CertificateProblem(dir); problem != "" {
				fmt.Fprintf(w, "Not ready: %s\n", clean(problem))
			}
		case report.Here != nil && report.Here.Cloud != nil: // "Shared: no" would sound as if the other computers had nothing
		default:
			fmt.Fprintln(w, "Shared: no. Turn it on with bonito share on.")
		}
	}
	printServerHere(w, report.Here)
	if report.Warning != "" {
		fmt.Fprintf(w, "Warning: %s\n", clean(report.Warning))
	}
	if len(report.Servers) == 0 {
		fmt.Fprintln(w, "Not signed in to any server.")
	}
	for _, s := range report.Servers {
		fmt.Fprintf(w, "\n%s  %s\n", clean(s.Name), clean(s.URL))
		if s.Error != "" {
			fmt.Fprintf(w, "  %s\n", clean(s.Error))
		}
		for _, d := range s.Drives {
			access := "read only"
			if d.Write {
				access = "read and write"
			}
			fmt.Fprintf(w, "  %s (%s)\n", clean(d.Name), access)
			for _, h := range d.Waiting {
				fmt.Fprintf(w, "    %s wants to %s, %s: bonito approve %s\n", clean(h.Actor.Label), wants(h), age(h.Created), clean(h.ID))
			}
			if d.Steering != nil {
				fmt.Fprintf(w, "    %s\n", newsLine(*d.Steering, s.Name+"/"+d.Name))
			}
		}
	}
	for _, m := range report.Mounts {
		m.print(w)
	}
	if atLoginLine != "" {
		fmt.Fprintf(w, "\n%s\n", atLoginLine)
	}
	return nil
}

// look asks one saved server for its drives and the deletes that wait there.
func look(ctx context.Context, env Env, s config.Server) (statusServer, error) {
	out := statusServer{Name: s.Name, URL: s.URL, Fingerprint: s.Fingerprint, Drives: []statusDrive{}}
	account := dial(s, session(env))
	drives, err := account.Drives(ctx)
	if err != nil {
		return out, err
	}
	for _, info := range drives {
		d, err := account.Open(ctx, info.ID)
		if err != nil {
			return out, err
		}
		holds, err := d.Holds(ctx)
		if err != nil {
			return out, err
		}
		holds = holds[max(0, len(holds)-statusHolds):]
		out.Drives = append(out.Drives, statusDrive{info, holds, steeringNews(ctx, d)})
	}
	return out, nil
}
