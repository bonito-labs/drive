package store

import (
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestCopyCodesAndSecrets(t *testing.T) {
	t.Parallel()
	l := lead(t)
	c := &clock{at: time.Now()}
	l.s.now = c.now
	code, _, err := l.s.NewCopyCode(bg)
	if err != nil {
		t.Fatal(err)
	}
	c.add(CopyCodeLife)
	if _, _, err := l.s.RedeemCopyCode(bg, code, "box"); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("an old code:", err)
	}
	code, _, err = l.s.NewCopyCode(bg)
	if err != nil {
		t.Fatal(err)
	}
	id, secret, err := l.s.RedeemCopyCode(bg, code, "box")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.s.RedeemCopyCode(bg, code, "box"); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("a code worked twice:", err)
	}
	if err := l.s.read(bg, func(q *conn) error {
		return q.copyRows("copy:", func(key string, value []byte) error {
			if strings.Contains(key+string(value), secret) || strings.Contains(key+string(value), code) {
				t.Error("kept as it is in", key)
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Account(secret, ""); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("a copy secret signs in:", err)
	}
	if err := l.s.CopyUsed(bg, id); err != nil {
		t.Fatal(err)
	}
	keys, err := l.s.CopyKeys(bg)
	if err != nil || len(keys) != 1 || keys[0].Name != "box" || keys[0].Used == nil {
		t.Fatal(keys, err)
	}
	if got, err := l.s.CopyFollower(bg, secret); err != nil || got != id {
		t.Fatal(got, err)
	}
	if err := l.s.RemoveCopyKey(bg, id); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.CopyFollower(bg, secret); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("a removed secret:", err)
	}
}
