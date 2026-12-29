package store

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestPendingAnswerBelongsToOneDrive(t *testing.T) {
	s, a, first := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, err := a.CreateDrive(bg, "Other")
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	rule := api.Rule{ID: "ask-first", Who: []api.TokenKind{api.DeviceToken}}
	setRules(t, first, rule)
	setRules(t, second, rule)
	req, id := putAside(t, first, put("new.txt", text("a")))
	hash, err := req.RequestHash()
	if err != nil {
		t.Fatal(err)
	}
	query := api.CommitRequest{Key: req.Key, AnswerFor: hash[:]}
	if _, err := second.Commit(bg, query); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("other drive: %v", err)
	}
	_, err = second.Commit(bg, req)
	var other *api.Error
	if !errors.As(err, &other) || other.Code != api.CodeHeld || other.Hold == "" || other.Hold == id {
		t.Fatalf("second hold: %v", err)
	}
	for drive, want := range map[api.Drive]string{first: id, second: other.Hold} {
		_, err := drive.Commit(bg, query)
		var held *api.Error
		if !errors.As(err, &held) || held.Code != api.CodeHeld || held.Hold != want {
			t.Fatalf("want hold %q, got %v", want, err)
		}
	}
}
