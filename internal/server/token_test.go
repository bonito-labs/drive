package server

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/client"
)

func TestTokens(t *testing.T) {
	t.Parallel()
	apitest.RunTokens(t, func(t *testing.T) apitest.Tokens {
		s, url := start(t)
		owner, err := s.Store.Setup(t.Context(), "Boss", "setup")
		if err != nil {
			t.Fatal(err)
		}
		boss := client.New(client.Config{URL: url, Token: owner.Secret})
		drive, err := boss.CreateDrive(t.Context(), "test")
		if err != nil {
			t.Fatal(err)
		}
		return apitest.Tokens{Owner: boss, Drive: drive.ID, SignIn: func(t *testing.T, secret string) api.Account {
			return client.New(client.Config{URL: url, Token: secret})
		}}
	})
}
