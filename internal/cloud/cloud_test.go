package cloud

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

func TestAddresses(t *testing.T) {
	for typed, want := range map[string]string{
		"https://abcd1234.supabase.co":                                 "https://abcd1234.supabase.co",
		" 'abcd1234.supabase.co/' ":                                    "https://abcd1234.supabase.co",
		"https://ABCD.supabase.co/rest/v1/":                            "https://abcd.supabase.co",
		"https://supabase.com/dashboard/project/abcd/settings/api?x=1": "https://abcd.supabase.co",
		"abcdefghijklmnopqrst":                                         "https://abcdefghijklmnopqrst.supabase.co",
		"http://127.0.0.1:54321":                                       "http://127.0.0.1:54321",
		"s3://files/bonito/?region=auto&endpoint=https://x.example":    "s3://files/bonito?endpoint=https%3A%2F%2Fx.example&region=auto",
	} {
		if got, err := ParseAddress(typed); err != nil || got != want {
			t.Errorf("%q: %q, %v", typed, got, err)
		}
	}
	for _, typed := range []string{"", "http://abcd.supabase.co", "https://me:pw@x.example", "https://supabase.com/dashboard", "ftp://x", "myproject", "https://my-project",
		"s3://", "s3://key:secret@files", "s3://files?key=1", "s3://files?endpoint=http://x.example", "sb_secret_abc", "eyJhbGciOi.x.y"} {
		got, err := ParseAddress(typed)
		if err == nil {
			t.Errorf("%q gave %q", typed, got)
		} else if len(typed) > 5 && strings.Contains(err.Error(), typed) {
			t.Errorf("%q is repeated in %q", typed, err)
		}
	}
}

func legacy(role, ref string) string {
	claims := fmt.Sprintf(`{"iss":"supabase","ref":%q,"role":%q}`, ref, role)
	return "eyJhbGciOiJIUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".c2lnbmF0dXJl"
}

func TestKeys(t *testing.T) {
	const project = "https://abcd.supabase.co"
	for name, c := range map[string]struct {
		s    Settings
		says string // "" for a good key
	}{
		"secret":            {Settings{Address: project, Key: "sb_secret_x1"}, ""},
		"service role":      {Settings{Address: project, Key: legacy("service_role", "abcd")}, ""},
		"self-hosted":       {Settings{Address: "https://base.example", Key: "anything"}, ""},
		"s3":                {Settings{Address: "s3://files", KeyID: "id", Key: "secret"}, ""},
		"publishable":       {Settings{Address: project, Key: "sb_publishable_x1"}, "publishable key"},
		"anon":              {Settings{Address: project, Key: legacy("anon", "abcd")}, "publishable key"},
		"of another":        {Settings{Address: project, Key: legacy("service_role", "wxyz")}, "another project"},
		"personal token":    {Settings{Address: project, Key: "sbp_0123"}, "not the secret key"},
		"nothing":           {Settings{Address: project}, "No key"},
		"s3 without its id": {Settings{Address: "s3://files", Key: "secret"}, "No key"},
		"two lines":         {Settings{Address: project, Key: "sb_secret_a\nb"}, "Copy it again"},
	} {
		err := c.s.Check()
		if (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && c.s.Key != "" && strings.Contains(err.Error(), c.s.Key) {
			t.Errorf("%s: the error has the key", name)
		}
	}
}

func TestSettingsStayPrivate(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	s := Settings{Address: "https://abcd.supabase.co", KeyID: "id-hidden", Key: "sb_secret_hidden"}
	if err := Save(home, data, s); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(home, data); err != nil || got != s {
		t.Fatalf("%v", err)
	}
	if err := privatefile.CheckFile(keyFile(home, data)); err != nil {
		t.Error(err)
	}
	if left, _ := os.ReadDir(data); len(left) != 0 {
		t.Error("the data folder got something")
	}
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "settings", s)
	if said := fmt.Sprintf("%v %+v %#v %s", s, s, s, log.String()); strings.Contains(said, "hidden") {
		t.Errorf("printed: %s", said)
	}
	if err := errors.Join(Forget(home, data), Forget(home, data)); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(home, data); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

func write(t *testing.T, name, text string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o600)); err != nil {
		t.Fatal(err)
	}
}

func read(name string) string {
	data, err := os.ReadFile(name)
	if err != nil {
		return ""
	}
	return string(data)
}

func TestFinishMissingStaging(t *testing.T) {
	for _, phase := range []Step{Clearing, Filling, Cleaning} {
		t.Run(string(phase), func(t *testing.T) {
			data := filepath.Join(t.TempDir(), "data")
			p := Place{ID: "log-1", From: data + ".leaving", Aside: filepath.Join(data, "leaving-old"), Leaving: true, Step: phase}
			old := filepath.Join(p.Aside, "bonito.db")
			write(t, old, "old")
			if phase == Filling {
				// The database moved, but the blocks may still be in staging.
				write(t, filepath.Join(data, "bonito.db"), "new")
			}
			if err := p.Save(data); err != nil {
				t.Fatal(err)
			}
			if err := Finish(data); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("missing staging or replacement database: %v", err)
			}
			if now, err := Of(data); err != nil || now == nil || *now != p || read(old) != "old" {
				t.Fatalf("lost recovery state: %+v %v", now, err)
			}
		})
	}
}

// A computer can go down at every point of an exchange.
func TestExchangeCutShort(t *testing.T) {
	defer func() { step = func() error { return nil } }()
	for _, leaving := range []bool{false, true} {
		for at := 0; ; at++ {
			data := t.TempDir()
			from, aside := filepath.Join(t.TempDir(), "from"), filepath.Join(data, "aside")
			write(t, filepath.Join(data, "bonito.db"), "old")
			write(t, filepath.Join(data, "bonito.db-wal"), "old log")
			write(t, filepath.Join(data, "blocks", "one"), "old")
			write(t, filepath.Join(data, "bucket.json"), "old")
			write(t, filepath.Join(from, "bucket.new"), "new")
			write(t, filepath.Join(data, "tls.key"), "ours")
			write(t, filepath.Join(from, "bonito.db"), "new")
			write(t, filepath.Join(from, "blocks", "two"), "new")
			write(t, filepath.Join(from, "tls.key"), "theirs")
			crash, n := errors.New("crash"), 0
			step = func() error {
				if n++; n == at+1 {
					return crash
				}
				return nil
			}
			p := Place{ID: "log-1", Address: "https://abcd.supabase.co", From: from, Aside: aside, KeepOld: !leaving, Leaving: leaving}
			err := p.Exchange(data)
			whole := err == nil
			if !whole {
				if !errors.Is(err, crash) {
					t.Fatal(err)
				}
				step = func() error { return nil }
				if err := Finish(data); err != nil {
					t.Fatalf("after a crash at %d: %v", at, err)
				}
			}
			if read(filepath.Join(data, "bonito.db")) != "new" || read(filepath.Join(data, "bonito.db-wal")) != "" || read(filepath.Join(data, "blocks", "two")) != "new" ||
				read(filepath.Join(data, "bucket.json")) != "" || read(filepath.Join(data, "bucket.new")) != "new" || read(filepath.Join(data, "blocks", "one")) != "" || read(filepath.Join(data, "tls.key")) != "ours" {
				t.Fatalf("a crash at %d mixed the files", at)
			}
			if _, err := os.Stat(from); err == nil {
				t.Errorf("a crash at %d left the source", at)
			}
			now, err := Of(data)
			if err != nil || leaving != (now == nil) || now != nil && *now != (Place{ID: p.ID, Address: p.Address}) {
				t.Fatalf("a crash at %d left %+v %v", at, now, err)
			}
			if kept := read(filepath.Join(aside, "bonito.db")) + read(filepath.Join(aside, "bonito.db-wal")); !leaving && kept != "oldold log" || leaving && kept != "" {
				t.Fatalf("a crash at %d kept %q", at, kept)
			}
			if whole {
				break
			}
		}
	}
}

type logOf struct {
	sharedlog.Shared
	o  remote.Objects
	id string
}

func (l logOf) ID() string { return l.id }
func (l logOf) Append(ctx context.Context, r sharedlog.Round) error {
	err := l.o.Create(ctx, fmt.Sprint("log/", r.Seq), []byte(r.Writer))
	if errors.Is(err, remote.ErrUnavailable) {
		return fmt.Errorf("%w: %w", sharedlog.ErrUnknown, err)
	} else if errors.Is(err, remote.ErrExists) {
		return sharedlog.ErrTaken
	}
	return err
}
func (l logOf) Read(ctx context.Context, seq int64) (sharedlog.Round, error) {
	r, err := l.o.Get(ctx, fmt.Sprint("log/", seq), 0, -1)
	if err != nil {
		return sharedlog.Round{}, err
	}
	defer r.Close()
	writer, err := io.ReadAll(r)
	return sharedlog.Round{Seq: seq, Writer: string(writer)}, err
}
func (l logOf) Latest(context.Context) (sharedlog.Snapshot, error) {
	return sharedlog.Snapshot{}, fs.ErrNotExist
}

func plug(t *testing.T, open func() (remote.Objects, error)) {
	t.Helper()
	objects, log := OpenObjects, OpenLog
	t.Cleanup(func() { OpenObjects, OpenLog = objects, log })
	OpenObjects = func(context.Context, Settings) (remote.Objects, error) { return open() }
	OpenLog = func(_ context.Context, o remote.Objects, _ sharedlog.Options) (sharedlog.Shared, error) {
		return logOf{o: o, id: "log-1"}, nil
	}
}

func TestLinkWatches(t *testing.T) {
	const key = "sb_secret_hidden/+"
	var trouble error
	bucket := remote.NewMemory()
	bucket.Before = func(context.Context, string, string) error { return trouble }
	reachable := false
	plug(t, func() (remote.Objects, error) {
		if !reachable {
			return nil, fmt.Errorf("dial: %w", remote.ErrUnavailable)
		}
		return bucket, nil
	})
	ctx, data := t.Context(), t.TempDir()
	var log bytes.Buffer
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	l := NewLink(data, "log-1", Settings{Address: "https://abcd.supabase.co", Key: key}, slog.New(slog.NewTextHandler(&log, nil)))
	l.now = func() time.Time { return now }

	// A computer that starts offline. Nothing was sent, so nothing is unknown.
	err := l.Append(ctx, sharedlog.Round{Seq: 1, Writer: "us"})
	if !errors.Is(err, remote.ErrUnavailable) || errors.Is(err, sharedlog.ErrUnknown) || l.ID() != "log-1" {
		t.Fatalf("%v", err)
	}
	if s := l.State(); s.Problem != Offline || !s.Since.Equal(now) || !strings.Contains(s.Message, "offline") {
		t.Fatalf("%+v", s)
	}
	began := now
	now, reachable = now.Add(time.Minute), true
	if err := l.Append(ctx, sharedlog.Round{Seq: 1, Writer: "us"}); err != nil {
		t.Fatal(err)
	}
	if s := l.State(); s.Problem != "" || !s.Since.IsZero() || !s.Sent.Equal(now) || !s.Received.IsZero() || l.SentBytes.Load() != 2 {
		t.Fatalf("%+v", s)
	}
	if _, err := l.Read(ctx, 1); err != nil || !l.State().Received.IsZero() {
		t.Fatal("our own change counts as received")
	}
	if err := bucket.Create(ctx, "log/2", []byte("them")); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, sharedlog.Round{Seq: 2, Writer: "us"}); !errors.Is(err, sharedlog.ErrTaken) || l.State().Problem != "" {
		t.Fatalf("%v %+v", err, l.State())
	}
	if _, err := l.Read(ctx, 2); err != nil || !l.State().Received.Equal(now) {
		t.Fatalf("%v %+v", err, l.State())
	}

	trouble = remote.ErrUnavailable
	if err := l.Append(ctx, sharedlog.Round{Seq: 3, Writer: "us"}); !errors.Is(err, sharedlog.ErrUnknown) || l.State().Problem != Offline {
		t.Fatalf("%v %+v", err, l.State())
	}
	since := l.State().Since
	trouble = fmt.Errorf("%w: %w", remote.ErrUnavailable, remote.ErrPaused)
	if _, err := l.Objects().Size(ctx, "blocks/x"); err == nil || l.State().Problem != Offline || !strings.Contains(l.State().Message, "is paused") {
		t.Fatalf("%v %+v", err, l.State())
	}
	now, trouble = now.Add(time.Hour), fmt.Errorf("401 for %s: %w", key, ErrRefused)
	if _, err := l.Objects().Size(ctx, "blocks/x"); !errors.Is(err, ErrRefused) || strings.Contains(err.Error(), "hidden") {
		t.Fatalf("%v", err)
	}
	if s := l.State(); s.Problem != BadKey || !s.Since.Equal(since) || !strings.Contains(s.Message, "bonito cloud connect") {
		t.Fatalf("%+v", s)
	}
	trouble = errors.New("PUT /x?key=sb_secret_hidden%2F%2B: bucket is full")
	err = l.Objects().Put(ctx, "blocks/x", nil)
	if s := l.State(); s.Problem != Other || strings.Contains(s.Message+err.Error(), "hidden") || !strings.Contains(s.Message, "bucket is full") {
		t.Fatalf("%v %+v", err, s)
	}
	trouble = nil
	if err := l.Objects().List(ctx, "", "", func(remote.Object) error { return io.ErrClosedPipe }); err != io.ErrClosedPipe || l.State().Problem != "" {
		t.Fatalf("a callback's error: %v %+v", err, l.State())
	}

	// A call that its caller gave up says nothing about the storage.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := l.Read(gone, 1); err == nil || l.State().Problem != "" {
		t.Fatalf("%v %+v", err, l.State())
	}
	l.Close()
	if _, err := l.Read(ctx, 1); err == nil || l.State().Problem != "" {
		t.Fatalf("%v %+v", err, l.State())
	}
	if s := LastState(data); !s.Sent.Equal(began.Add(time.Minute)) || !s.Received.Equal(began.Add(time.Minute)) {
		t.Fatalf("%+v", s)
	}
	if strings.Contains(log.String(), "hidden") {
		t.Fatalf("the log has the key: %s", log.String())
	}
}

// A connection can die without a word, as when a computer wakes up elsewhere.
func TestLinkSilentStorage(t *testing.T) {
	defer func(was time.Duration) { answerWait = was }(answerWait)
	answerWait = 50 * time.Millisecond
	silent := false
	bucket := remote.NewMemory()
	bucket.Before = func(ctx context.Context, _, _ string) error {
		if silent {
			<-ctx.Done()
			return fmt.Errorf("%w: %w", remote.ErrUnavailable, ctx.Err())
		}
		return nil
	}
	plug(t, func() (remote.Objects, error) { return bucket, nil })
	ctx := t.Context()
	l := NewLink("", "log-1", Settings{Address: "https://abcd.supabase.co", Key: "k"}, slog.New(slog.DiscardHandler))
	defer l.Close()
	if err := l.Append(ctx, sharedlog.Round{Seq: 1, Writer: "them"}); err != nil {
		t.Fatal(err)
	}
	r, err := l.Objects().Get(ctx, "log/1", 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * answerWait) // a download that has begun may take longer
	if data, err := io.ReadAll(r); err != nil || string(data) != "them" {
		t.Errorf("%q %v", data, err)
	}
	r.Close()

	silent = true
	for what, call := range map[string]func() error{
		"read": func() error { _, err := l.Read(ctx, 1); return err },
		"get":  func() error { _, err := l.Objects().Get(ctx, "log/1", 0, -1); return err },
		"size": func() error { _, err := l.Objects().Size(ctx, "log/1"); return err },
		"list": func() error {
			return l.Objects().List(ctx, "", "", func(remote.Object) error { return nil })
		},
	} {
		err := call()
		if !errors.Is(err, remote.ErrUnavailable) || errors.Is(err, context.Canceled) || l.State().Problem != Offline {
			t.Errorf("%s: %v %+v", what, err, l.State())
		}
	}
	if err := l.Append(ctx, sharedlog.Round{Seq: 2, Writer: "us"}); !errors.Is(err, remote.ErrUnavailable) || errors.Is(err, sharedlog.ErrUnknown) {
		t.Errorf("append while offline: %v", err)
	}
	silent = false
	if _, err := l.Read(ctx, 1); err != nil || l.State().Problem != "" {
		t.Errorf("%v %+v", err, l.State())
	}
}

// bonito up does not wait long for a server that starts without an answer.
func TestLinkStartsWithSilentStorage(t *testing.T) {
	defer func(was time.Duration) { firstWait = was }(firstWait)
	firstWait = 50 * time.Millisecond
	bucket := remote.NewMemory()
	bucket.Before = func(ctx context.Context, _, _ string) error { <-ctx.Done(); return ctx.Err() }
	plug(t, func() (remote.Objects, error) { return bucket, nil })
	OpenLog = func(ctx context.Context, o remote.Objects, _ sharedlog.Options) (sharedlog.Shared, error) {
		return nil, o.Create(ctx, "id", nil)
	}
	l := NewLink("", "log-1", Settings{Address: "https://abcd.supabase.co", Key: "k"}, slog.New(slog.DiscardHandler))
	defer l.Close()
	began := time.Now()
	if _, err := l.Read(t.Context(), 1); !errors.Is(err, remote.ErrUnavailable) || l.State().Problem != Offline || time.Since(began) > answerWait/2 {
		t.Errorf("%v %+v after %s", err, l.State(), time.Since(began))
	}
}

func TestLinkRefusesOtherData(t *testing.T) {
	plug(t, func() (remote.Objects, error) { return remote.NewMemory(), nil })
	l := NewLink("", "log-2", Settings{Address: "https://abcd.supabase.co", Key: "k"}, slog.New(slog.DiscardHandler))
	defer l.Close()
	if err := l.Append(t.Context(), sharedlog.Round{Seq: 1}); err == nil || !strings.Contains(err.Error(), "other drives") {
		t.Fatal(err)
	}
	none := NewLink("", "log-1", Settings{Address: "https://abcd.supabase.co"}, slog.New(slog.DiscardHandler))
	defer none.Close()
	if _, err := none.Read(t.Context(), 1); !errors.Is(err, ErrRefused) {
		t.Fatalf("without a key: %v", err)
	}
}
