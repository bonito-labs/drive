package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

func TestOnlyTheAdminLinksStorage(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	held := map[string][]byte{}
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		data, ok := held[r.URL.Path]
		switch {
		case r.Method == http.MethodPut:
			held[r.URL.Path], _ = io.ReadAll(r.Body)
		case r.Method == http.MethodDelete:
			delete(held, r.URL.Path)
		case !ok:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.Write(data)
		}
	}))
	defer bucket.Close()
	s, local, _ := listening(t, t.TempDir(), Listen{})
	admin, err := s.Store.Setup(ctx, "Ann", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	guest, err := s.Store.AddUser(ctx, api.User{Name: "Bo"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Store.Issue(ctx, guest.ID, api.TokenRequest{Label: "bo", Kind: api.DeviceToken})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.Account(admin.Secret)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := account.CreateToken(ctx, api.TokenRequest{Label: "bot", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	address := "s3://files?endpoint=" + bucket.URL
	link := `{"bucket":"` + address + `","keys":{"id":"key","secret":"hidden-secret"}}`
	for _, tt := range []struct {
		token, method, body string
		status              int
		bucket              string
	}{
		{"", "GET", "", 401, ""},
		{"", "POST", link, 401, ""},
		{other.Secret, "GET", "", 403, ""},
		{other.Secret, "POST", link, 403, ""},
		{agent.Secret, "POST", link, 403, ""},
		{admin.Secret, "POST", `{"bucket":"s3://files"}`, 400, ""},
		{admin.Secret, "POST", strings.Replace(link, "s3://", "ftp://", 1), 400, ""},
		{admin.Secret, "GET", "", 200, ""},
		{admin.Secret, "POST", link, 200, address},
		{admin.Secret, "GET", "", 200, address},
	} {
		req, err := http.NewRequest(tt.method, local+"/v1/storage", strings.NewReader(tt.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if tt.token != "" {
			req.Header.Set("Authorization", "Bearer "+tt.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		said, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != tt.status {
			t.Fatalf("%s %s: got %d %s %v", tt.method, tt.body, resp.StatusCode, said, err)
		}
		if strings.Contains(string(said), "hidden-secret") {
			t.Fatalf("the answer has the secret: %s", said)
		}
		var now store.Storage
		if tt.status == 200 {
			if err := json.Unmarshal(said, &now); err != nil || now.Bucket != tt.bucket {
				t.Fatalf("%s: %+v %v, want %q", tt.method, now, err, tt.bucket)
			}
		}
	}
}
