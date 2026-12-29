package mcp

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestRequestsOfManyValuesAreRefused(t *testing.T) {
	m := apitest.NewMem("test")
	s, h := web(t, m, map[string]bool{"Bearer x": true})
	send := func(arguments string) (int, string) {
		t.Helper()
		req, err := http.NewRequest("POST", s.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write","arguments":`+arguments+`}}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer x")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		text, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, string(text)
	}
	if status, text := send(`{"x":[` + strings.Repeat("{},", maxValues) + `{}]}`); status != 400 || !strings.Contains(text, "too many values") {
		t.Fatal(status, text)
	}

	// What stands in a text does not count, and more large ones than are
	// decoded at once all get their turn.
	long := strings.Repeat(`,[{\"\\`, 300_000)
	var wg sync.WaitGroup
	for _, name := range strings.Split("abcdefghij", "") {
		wg.Go(func() {
			if status, text := send(`{"path":"` + name + `","content":"` + long + `"}`); status != 200 || strings.Contains(text, `"isError":true`) {
				t.Error(name, status, text[:min(len(text), 300)])
			}
		})
	}
	wg.Wait()
	want(t, len(h.large), 0)
	want(t, len(content(t, m.Open(ada), "j")), 5*300_000)
}
