package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/client"
)

func init() {
	register(Command{Name: "open", Summary: "Open your files in the browser", Run: openConsole})
}

const browserLink = 5 * time.Minute

// openBrowser shows an address in the person's browser. Tests replace it.
var openBrowser = func(address string) error {
	name, args := "xdg-open", []string{address}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", address}
	}
	return withoutKeys(exec.Command(name, args...)).Run()
}

func openConsole(ctx context.Context, env Env, args []string) error {
	fs := flags("open")
	server := fs.String("server", "", "the saved `server` to open")
	only := fs.Bool("print", false, "print the link instead of opening it")
	if _, ok, err := parse(env, fs, args, "open", 0); !ok {
		return err
	}
	_, saved, err := openAccount(ctx, env, *server)
	if err != nil {
		return err
	}
	made, err := client.SignInLink(ctx, clientConfig(saved), browserLink)
	if err != nil {
		return err
	}
	link, err := url.Parse(made.URL)
	if err != nil || (link.Scheme != "http" && link.Scheme != "https") || link.Host == "" || clean(made.URL) != made.URL {
		return errors.New("The server sent a link that cannot be opened. Check the server you are signed in to.")
	}
	// On the server's own computer, stay on this computer: the address for
	// others would make the browser warn about the certificate.
	if code, _, own := strings.Cut(link.Fragment, "."); onThisComputer(saved.URL) && (own || onThisComputer(made.URL)) {
		own, err := url.Parse(saved.URL)
		if err != nil {
			return err
		}
		link.Scheme, link.Host = own.Scheme, own.Host
		link.Fragment, link.RawFragment = code, ""
	}
	if !*only && browse(env) {
		if err := openBrowser(link.String()); err == nil {
			fmt.Fprintln(env.Stderr, "Opened your files in the browser.")
			return nil
		}
		fmt.Fprintln(env.Stderr, "Could not open a browser. Open this link yourself. It works once, for 5 minutes.")
	}
	fmt.Fprintln(env.Stdout, link.String())
	return nil
}
