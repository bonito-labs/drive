package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/bonito-labs/drive/internal/cloud"
)

// The key is never a flag, since a shell would keep it in its history.
const (
	cloudURLVar = "BONITO_CLOUD_URL"
	cloudKeyVar = "BONITO_CLOUD_KEY"
)

var errStoppedAsking = errors.New("Stopped. Nothing was changed.")

// askSettings finds out where the storage is and the key to it. before is the
// address that this computer is connected to already, if any.
func askSettings(ctx context.Context, env Env, typed, before string, keyFromInput bool) (cloud.Settings, error) {
	var s cloud.Settings
	person := isTerminal(env.Stdin) && !keyFromInput
	typed = cmp.Or(typed, env.Getenv(cloudURLVar))
	if typed == "" && person {
		if before == "" {
			fmt.Fprintln(env.Stderr, "In the Supabase dashboard, open your project, then Project Settings. The URL is under Data API and the secret key under API Keys.")
		}
		question := "Project URL: "
		if before != "" {
			question = "Project URL [" + clean(before) + "]: "
		}
		fmt.Fprint(env.Stderr, question)
		var err error
		if typed, err = answer(ctx, env.Stdin); err != nil {
			return s, err
		}
	}
	typed = cmp.Or(typed, before)
	if typed == "" {
		return s, Usagef("give the project URL, as in bonito cloud connect https://abcdefgh.supabase.co, or set %s", cloudURLVar)
	}
	var err error
	if s.Address, err = cloud.ParseAddress(typed); err != nil {
		return s, err
	}
	what := "Secret key"
	if s.S3() {
		what = "Secret access key"
		s.KeyID, s.Key = env.Getenv("AWS_ACCESS_KEY_ID"), env.Getenv("AWS_SECRET_ACCESS_KEY")
		if s.KeyID == "" && (person || keyFromInput) {
			if person {
				fmt.Fprint(env.Stderr, "Access key ID: ")
			}
			if s.KeyID, err = answer(ctx, env.Stdin); err != nil {
				return s, err
			}
		}
	}
	s.Key = cmp.Or(env.Getenv(cloudKeyVar), s.Key)
	switch {
	case keyFromInput:
		s.Key, err = answer(ctx, env.Stdin)
	case s.Key != "":
	case person:
		s.Key, err = hiddenAnswer(ctx, env, what+" (it is not shown): ")
	default:
		names := cloudKeyVar
		if s.S3() {
			names = "AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY"
		}
		return s, Usagef("there is nobody to ask for the key. Set %s, or add --key-stdin and send the key to the input", names)
	}
	if err != nil {
		return s, err
	}
	return s, s.Check()
}

// answer reads one line and nothing after it. Ctrl-C ends it.
func answer(ctx context.Context, r io.Reader) (string, error) {
	type read struct {
		line string
		err  error
	}
	got := make(chan read, 1)
	go func() {
		var line []byte
		one := make([]byte, 1)
		for len(line) < 8192 {
			n, err := r.Read(one)
			if n == 1 {
				if one[0] == '\n' {
					break
				}
				line = append(line, one[0])
			}
			if err == io.EOF {
				break
			} else if err != nil {
				got <- read{"", err}
				return
			}
		}
		got <- read{strings.TrimSpace(string(line)), nil}
	}()
	select {
	case r := <-got:
		return r.line, r.err
	case <-ctx.Done():
		return "", errStoppedAsking
	}
}

// hideTyping turns off what a terminal shows of the typed text. Tests replace it.
var hideTyping = noEcho

func hiddenAnswer(ctx context.Context, env Env, question string) (string, error) {
	fmt.Fprint(env.Stderr, question)
	defer fmt.Fprintln(env.Stderr)
	if f, ok := env.Stdin.(*os.File); ok {
		back, err := hideTyping(f)
		if err != nil {
			return "", fmt.Errorf("This terminal cannot hide what you type, so nothing was read. Set %s instead.", cloudKeyVar)
		}
		defer back()
	}
	return answer(ctx, env.Stdin)
}
