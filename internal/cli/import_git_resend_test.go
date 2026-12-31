package cli

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/gitio"
)

// forgetful cleans up the first blocks it gets before a commit names them.
type forgetful struct {
	api.Drive
	forget int
}

func (d *forgetful) PutBlock(ctx context.Context, hash string, data []byte) error {
	if d.forget > 0 {
		d.forget--
		return nil
	}
	return d.Drive.PutBlock(ctx, hash, data)
}

func TestImportGitSendsAgainWhatIsMissing(t *testing.T) {
	for _, forget := range []int{1, 2, 100} {
		data := bytes.Repeat([]byte("a line of a large file\n"), 5000)
		d := &forgetful{apitest.NewMem("Work").Open(apitest.Grant{Owner: true, Actor: api.Actor{User: "u1", Name: "Ada"}}), forget}
		asked, ask := io.Pipe()
		said, say := io.Pipe()
		go func() {
			for in := bufio.NewScanner(asked); in.Scan(); {
				fmt.Fprintf(say, "%s blob %d\n%s\n", in.Text(), len(data), data)
			}
		}()
		g := &gitImport{d: d, root: &gitNode{kids: map[string]*gitNode{}}}
		n := &gitNode{}
		g.attach(n, "large.txt")
		g.ops = []gitOp{{kind: api.OpPut, node: n, to: "large.txt", blob: "b1"}}
		_, err := g.send(t.Context(), gitio.LogCommit{ID: "c1"}, "add", "", 0, &catFile{ask, bufio.NewReader(said)})
		ask.Close()
		said.Close()
		if forget == 100 {
			if api.CodeOf(err) != api.CodeMissing {
				t.Fatal("it did not give up:", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(forget, err)
		}
		e, err := d.Stat(t.Context(), "large.txt")
		if err != nil || e.Size != int64(len(data)) || n.rev != e.Rev {
			t.Fatal(e, n.rev, err)
		}
	}
}
