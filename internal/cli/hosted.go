package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/server"
)

func init() {
	register(Command{Name: "relay-connect", Summary: "Save a hosted Bonito relay using --signup or a private activation code", Run: func(ctx context.Context, env Env, args []string) error {
		return connectHostedRelay(ctx, env, args, nil)
	}})
}

func hostedRelayPath(env Env) (string, error) {
	dir, err := configDir(env)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "hosted-relay.json"), nil
}

func connectHostedRelay(ctx context.Context, env Env, args []string, transport http.RoundTripper) error {
	fs := flags("relay-connect")
	service := fs.String("service", "", "HTTPS origin of the hosted relay enrollment service")
	signup := fs.Bool("signup", false, "request a new drive without an activation code on a service with open registration")
	replace := fs.Bool("replace", false, "replace the saved hosted relay on this computer")
	if _, ok, err := parse(env, fs, args, "relay-connect --service https://HOST [--signup] [--replace]", 0); !ok {
		return err
	}
	u, err := url.Parse(*service)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return Usagef("give the HTTPS service address, as in --service https://relay.example.com")
	}
	u.Path = "/v1/relay"
	path, err := hostedRelayPath(env)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	// Serialize redemption as well as publication. A second signup or
	// activation can consume a slot even if its file is never published.
	lock, err := tryLock(filepath.Join(filepath.Dir(path), "hosted-relay.lock"))
	if err != nil {
		return fmt.Errorf("cannot lock hosted relay enrollment: %w", err)
	}
	defer lock.Close()
	if info, err := os.Lstat(path); err == nil {
		if !*replace {
			return errors.New("A hosted relay is already saved. Use bonito up --hosted or add --replace to change it.")
		}
		if !info.Mode().IsRegular() {
			return errors.New("cannot replace hosted relay configuration: expected a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Check that private storage is available before redeeming a code.
	f, err := privatefile.CreateTemp(path)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			os.Remove(f.Name())
		}
	}()
	defer f.Close()

	var code string
	if *signup {
		u.Path = "/v1/signup"
	} else {
		if isTerminal(env.Stdin) {
			code, err = hiddenAnswer(ctx, env, "Relay activation code (hidden): ")
		} else {
			code, err = answer(ctx, env.Stdin)
		}
		if err != nil {
			return errors.New("Could not read the activation code. Pipe it to standard input or use a terminal with hidden input.")
		}
		if len(code) < 26 || len(code) > 128 || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
			return Usagef("provide the relay activation code on standard input")
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	if err != nil {
		return err
	}
	if !*signup {
		req.Header.Set("Authorization", "Bearer "+code)
	}
	client := http.Client{
		Transport:     transport,
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		// A malformed response header can appear in the transport error.
		return errors.New("Could not connect securely to the relay service. Check its HTTPS address and your connection.")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if *signup {
			switch resp.StatusCode {
			case 404:
				return errors.New("This relay requires an activation code. Omit --signup.")
			case 429:
				return errors.New("Too many registration attempts. Try again later.")
			case 503:
				return errors.New("Relay signup is unavailable or at capacity.")
			}
			return fmt.Errorf("relay signup failed (HTTP %d)", resp.StatusCode)
		}
		return fmt.Errorf("relay enrollment failed (HTTP %d). Check the service address and activation code.", resp.StatusCode)
	}
	const maxSize = 16 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	var cfg server.RelayConfig
	if err != nil || len(data) > maxSize || json.Unmarshal(data, &cfg) != nil {
		return errors.New("invalid relay service response")
	}
	// Save only the connection fields and validate with the drive's own reader.
	if err := json.NewEncoder(f).Encode(cfg); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := server.ReadRelay(f.Name()); err != nil {
		return err
	}
	if *replace {
		err = os.Rename(f.Name(), path)
	} else {
		// Never overwrite a file added outside relay-connect.
		err = os.Link(f.Name(), path)
	}
	if err != nil {
		keep = true
		return fmt.Errorf("enrollment succeeded but saving failed: %w. Keep the private configuration at %s and use it with bonito up --relay", err, clean(f.Name()))
	}
	fmt.Fprintln(env.Stdout, "Hosted relay saved. Start your drive with bonito up --hosted.")
	if *signup {
		fmt.Fprintln(env.Stdout, "Connect soon to keep this registration. Unused signups expire after 24 hours by default.")
	}
	return nil
}

func selectRelay(env Env, hosted bool, file *string) error {
	// A relay exposes the drive just like an explicit share on.
	if hosted || *file != "" {
		if err := noAgent(env); err != nil {
			return err
		}
	}
	if !hosted {
		return nil
	}
	if *file != "" {
		return Usagef("choose --hosted or --relay")
	}
	path, err := hostedRelayPath(env)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return errors.New("Connect to a hosted relay first with bonito relay-connect --service https://HOST.")
	} else if err != nil {
		return err
	}
	*file = path
	return nil
}
