package vfs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

type retryWithdrawal struct {
	api.Drive
	puts, attempts atomic.Int32
}

func (d *retryWithdrawal) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	if q.WithdrawIf != nil && d.attempts.Add(1) == 1 {
		return api.CommitResult{}, errDown
	}
	if q.AnswerFor == nil {
		d.puts.Add(1)
	}
	return d.Drive.Commit(ctx, q)
}

// Asking again under a new key would make our own pending save look shared.
// The next unlink could never withdraw it.
func TestRecreatePendingSave(t *testing.T) {
	for _, when := range []string{"before send", "after send"} {
		t.Run(when, func(t *testing.T) {
			m := apitest.NewMem("team")
			who := actor("ada")
			who.Kind = api.AgentToken
			agent := &retryWithdrawal{Drive: m.Open(apitest.Grant{Actor: who})}
			owner := m.Open(apitest.Grant{Actor: actor("olga"), Owner: true})
			r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: agent}}
			_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate}, Effect: api.RuleHold}}})
			r.do(err)
			r.open()
			t.Cleanup(func() { r.fs.Close() })
			mtime := time.Now().Add(time.Hour).UTC() // reopening takes the later of the journal and local data times
			save := func(reopen bool) {
				func() {
					r.fs.order.Lock()
					defer r.fs.order.Unlock()
					r.do(r.save("new.txt", "A"))
					ino, err := r.walk("new.txt")
					r.do(err)
					_, err = r.fs.Setattr(bg, ino, fsys.SetAttr{ModTime: &mtime})
					r.do(err)
					if reopen {
						r.fs.cancel()
					}
				}()
				if reopen {
					r.do(r.fs.Close())
					r.open()
				}
				ino, err := r.walk("new.txt")
				r.do(err)
				r.waitFor("pending save", func() bool {
					r.fs.mu.Lock()
					defer r.fs.mu.Unlock()
					return r.fs.nodes[ino].Hold != ""
				})
			}
			save(false)
			r.do(r.remove("new.txt"))
			r.waitFor("withdrawal", func() bool { return agent.attempts.Load() != 0 })
			save(when == "before send")
			r.do(r.fs.Close())
			waiting, err := Waiting(r.dir)
			r.do(err)
			if len(waiting) != 1 || agent.puts.Load() != 1 {
				t.Errorf("waiting %v, puts %d", waiting, agent.puts.Load())
			}
			r.open()
			r.waitFor("news", r.fs.current.Load)
			equal(t, "wanted", r.tree(), map[string]string{"new.txt": "A"})
			r.do(r.remove("new.txt"))
			ctx, cancel := context.WithTimeout(bg, 2*time.Second)
			defer cancel()
			left := r.fs.Flush(ctx)
			holds, err := owner.Holds(bg)
			r.do(err)
			if left != 0 || len(holds) != 0 {
				t.Fatalf("after final unlink: %d left, %d approvals", left, len(holds))
			}
		})
	}
}
