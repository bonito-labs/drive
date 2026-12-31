package remote

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"testing"
)

// unlucky is a network that drops some requests and some answers.
type unlucky struct{ http.RoundTripper }

func (u unlucky) RoundTrip(r *http.Request) (*http.Response, error) {
	turn := rand.N(6)
	if turn == 0 {
		return nil, errors.New("the request got lost")
	}
	res, err := u.RoundTripper.RoundTrip(r)
	if turn <= 2 && err == nil {
		res.Body.Close()
		return nil, errors.New("the answer got lost")
	}
	return res, err
}

func TestUnluckyRace(t *testing.T) {
	both(t, func(t *testing.T, _ *fake, o Objects) { unluckyRace(t, o) })
}

// Whatever Create says has to be true, also in a race on a bad network.
func unluckyRace(t *testing.T, o Objects) {
	switch o := quick(o).(type) {
	case *s3:
		o.http = &http.Client{Transport: unlucky{o.http.Transport}}
	case *supabase:
		o.http = &http.Client{Transport: unlucky{o.http.Transport}}
	}
	ctx := t.Context()
	unknown := 0
	for round := range 40 {
		name := fmt.Sprint("unlucky/", round)
		var results [8]error
		var group sync.WaitGroup
		for i := range results {
			group.Go(func() { results[i] = o.Create(ctx, name, fmt.Append(nil, i)) })
		}
		group.Wait()
		got, err := part(o, ctx, name, 0, -1)
		for errors.Is(err, ErrUnavailable) {
			got, err = part(o, ctx, name, 0, -1)
		}
		won := 0
		for i, result := range results {
			mine := string(got) == fmt.Sprint(i)
			switch {
			case result == nil && mine:
				won++
			case errors.Is(result, ErrUnavailable):
				unknown++
				if mine {
					won++
				}
			case !errors.Is(result, ErrExists) || mine || err != nil:
				t.Errorf("round %d: %d was told %v, and %q is there, %v", round, i, result, got, err)
			}
		}
		if err == nil && won != 1 {
			t.Errorf("round %d: %d won, and %q is there", round, won, got)
		}
		for o.Delete(ctx, name) != nil {
		}
	}
	t.Log(unknown, "of 320 calls could not know")
}
