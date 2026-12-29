package history

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/store"
)

var (
	ada   = api.Actor{User: "u1", Name: "Ada"}
	robot = api.Actor{User: "u1", Name: "Ada", Label: "Claude Code", Session: "s1"}
	bob   = api.Actor{User: "u2", Name: "Bob"}
)

type drive struct {
	*testing.T
	open func(api.Actor) api.Drive
	api.Drive
}

func newDrive(t *testing.T) *drive {
	mem := apitest.NewMem("test")
	open := func(a api.Actor) api.Drive { return mem.Open(apitest.Grant{Actor: a}) }
	return &drive{t, open, open(ada)}
}

func (d *drive) as(a api.Actor) *drive { return &drive{d.T, d.open, d.open(a)} }

// realDrives makes drives in the store that servers use.
func realDrives(t *testing.T) func(t *testing.T) *drive {
	ctx := context.Background()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(t.TempDir(), store.Options{})
	must(err)
	t.Cleanup(func() { s.Close() })
	first, err := s.Setup(ctx, ada.Name, "laptop")
	must(err)
	boss, err := s.Account(first.Secret, "")
	must(err)
	me, err := boss.Me(ctx)
	must(err)
	other, err := s.AddUser(ctx, api.User{Name: bob.Name})
	must(err)
	token := func(user, label, session string) api.Account {
		made, err := s.Issue(ctx, user, api.TokenRequest{Label: label, Kind: api.DeviceToken})
		must(err)
		a, err := s.Account(made.Secret, session)
		must(err)
		return a
	}
	accounts := map[api.Actor]api.Account{
		ada: boss, robot: token(me.User.ID, robot.Label, robot.Session), bob: token(other.ID, "phone", ""),
	}
	made := 0
	return func(t *testing.T) *drive {
		made++
		info, err := boss.CreateDrive(ctx, fmt.Sprint("d", made))
		must(err)
		must(boss.SetMember(ctx, info.ID, other.ID, api.Editor))
		open := func(a api.Actor) api.Drive {
			d, err := accounts[a].Open(ctx, info.ID)
			must(err)
			return d
		}
		return &drive{t, open, open(ada)}
	}
}

func (d *drive) commit(ops ...api.Op) int64 {
	d.Helper()
	result, err := d.Commit(context.Background(), api.CommitRequest{Key: api.NewKey(), Ops: ops})
	if err != nil {
		d.Fatalf("commit %+v: %v", ops, err)
	}
	return result.Seq
}

func (d *drive) entry(path string) api.Entry {
	d.Helper()
	e, err := d.Stat(context.Background(), path)
	if err != nil {
		d.Fatalf("stat %s: %v", path, err)
	}
	return e
}

func (d *drive) write(path, text string) int64 {
	d.Helper()
	e, _ := d.Stat(context.Background(), path)
	return d.commit(api.Op{Kind: api.OpPut, Path: path, Base: e.Rev, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
}

func (d *drive) move(from, to string) int64 {
	d.Helper()
	e := d.entry(from)
	return d.commit(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to})
}

func (d *drive) remove(path string) int64 {
	d.Helper()
	e := d.entry(path)
	base := e.Rev
	if e.Kind == api.Folder {
		info, _ := d.Info(context.Background())
		base = info.Seq
	}
	return d.commit(api.Op{Kind: api.OpDelete, ID: e.ID, Base: base})
}

// tree writes the whole drive down, one line per entry.
func (d *drive) tree() string {
	d.Helper()
	page, err := d.List(context.Background(), api.ListOptions{Recursive: true})
	if err != nil {
		d.Fatal(err)
	}
	var out strings.Builder
	for _, e := range page.Entries {
		if e.Kind == api.Folder {
			fmt.Fprintf(&out, "%s/\n", e.Path)
			continue
		}
		data, err := apitest.ReadAll(context.Background(), d, e.ID, e.Rev)
		if err != nil {
			d.Fatal(err)
		}
		fmt.Fprintf(&out, "%s %q\n", e.Path, data)
	}
	return out.String()
}

func (d *drive) log() {
	page, _ := d.Changes(context.Background(), 0, 0)
	for _, c := range page.Changes {
		d.Logf("%d %s %s %s by %s from %q, was %d, deleted %v, %s", c.Seq, c.Kind, c.Entry.ID, c.Entry.Path, who(c.Entry.Actor), c.From, c.PrevRev, c.Entry.Deleted, c.Message)
	}
}

func (d *drive) undo(s Selection) Result {
	d.Helper()
	before := d.tree()
	dry, err := Undo(context.Background(), d, s, Options{DryRun: true})
	if err != nil {
		d.Fatalf("dry run: %v", err)
	}
	if d.tree() != before || len(dry.Commits) > 0 {
		d.Fatal("a dry run changed something")
	}
	result, err := Undo(context.Background(), d, s, Options{})
	if err != nil {
		d.log()
		d.Fatalf("undo %+v: %v\n%s\n%v", s, err, before, dry.Done)
	}
	if fmt.Sprint(dry.Done, dry.Left) != fmt.Sprint(result.Done, result.Left) {
		d.Fatalf("the dry run said\n%v\n%v\nand it did\n%v\n%v", dry.Done, dry.Left, result.Done, result.Left)
	}
	return result
}

func (d *drive) want(tree string) {
	d.Helper()
	if got := d.tree(); got != tree {
		d.Fatalf("got\n%s\nwant\n%s", got, tree)
	}
}

func lines(from, to int, change ...string) string {
	var out strings.Builder
	for i := from; i <= to; i++ {
		text := fmt.Sprintf("line %d", i)
		for c := 0; c < len(change); c += 2 {
			if change[c] == fmt.Sprint(i) {
				text = change[c+1]
			}
		}
		out.WriteString(text + "\n")
	}
	return out.String()
}

func TestUndoSession(t *testing.T) {
	session := Selection{Session: "s1"}
	for _, c := range []struct {
		name   string
		before func(d *drive)
		agent  func(d *drive)
		later  func(d *drive)
		want   string // "" is the state before the agent
		left   []string
	}{
		{"edits, new files and a delete",
			func(d *drive) { d.write("a.md", "a\n"); d.write("b.md", "b\n") },
			func(d *drive) { d.write("a.md", "A\n"); d.write("new/x.md", "x\n"); d.remove("b.md") }, nil, "", nil},
		{"many edits of one file",
			func(d *drive) { d.write("a.md", "1\n") },
			func(d *drive) { d.write("a.md", "2\n"); d.write("a.md", "3\n") }, nil, "", nil},
		{"a later edit elsewhere in the file stays",
			func(d *drive) { d.write("a.md", lines(1, 9)) },
			func(d *drive) { d.write("a.md", lines(1, 9, "2", "robot")) },
			func(d *drive) { d.write("a.md", lines(1, 9, "2", "robot", "8", "bob")) },
			fmt.Sprintf("a.md %q\n", lines(1, 9, "8", "bob")), nil},
		{"a later edit of the same line stays, and so does the file",
			func(d *drive) { d.write("a.md", lines(1, 9)) },
			func(d *drive) { d.write("a.md", lines(1, 9, "2", "robot")) },
			func(d *drive) { d.write("a.md", lines(1, 9, "2", "robot and bob")) },
			fmt.Sprintf("a.md %q\n", lines(1, 9, "2", "robot and bob")), []string{"a.md"}},
		{"a later edit of a new file stays",
			func(d *drive) {}, func(d *drive) { d.write("n/a.md", "1\n"); d.write("n/b.md", "1\n") },
			func(d *drive) { d.write("n/a.md", "2\n") }, "n/\nn/a.md \"2\\n\"\n", []string{"n", "n/a.md"}},
		{"a later file in a new folder stays",
			func(d *drive) {}, func(d *drive) { d.write("n/a.md", "1\n") },
			func(d *drive) { d.write("n/b.md", "2\n") }, "n/\nn/b.md \"2\\n\"\n", []string{"n"}},
		{"moves", func(d *drive) { d.write("d/a.md", "1\n"); d.write("e/b.md", "2\n") },
			func(d *drive) { d.move("d/a.md", "f/c.md"); d.move("e", "g") }, nil, "", nil},
		{"a later move wins", func(d *drive) { d.write("a.md", "1\n") },
			func(d *drive) { d.write("a.md", "2\n"); d.move("a.md", "b.md") }, func(d *drive) { d.move("b.md", "c.md") }, "c.md \"1\\n\"\n", nil},
		{"the parent moved later", func(d *drive) { d.write("d/a.md", "1\n") },
			func(d *drive) { d.move("d/a.md", "a.md") }, func(d *drive) { d.move("d", "e") }, "e/\ne/a.md \"1\\n\"\n", nil},
		{"swapped names", func(d *drive) { d.write("a.md", "1\n"); d.write("b.md", "2\n") },
			func(d *drive) { d.move("a.md", "t"); d.move("b.md", "a.md"); d.move("t", "b.md") }, nil, "", nil},
		{"replaced by a new file", func(d *drive) { d.write("a.md", "1\n") },
			func(d *drive) { d.remove("a.md"); d.write("a.md", "2\n") }, nil, "", nil},
		{"a file became a folder", func(d *drive) { d.write("a", "1\n") },
			func(d *drive) { d.move("a", "t"); d.write("a/x", "2\n"); d.move("t", "a/old") }, nil, "", nil},
		{"a deleted folder with an edited file", func(d *drive) { d.write("d/s/a.md", "1\n"); d.write("d/b.md", "1\n") },
			func(d *drive) { d.write("d/s/a.md", "2\n"); d.remove("d") }, nil, "", nil},
		{"a file, then its folder", func(d *drive) { d.write("d/a.md", "1\n"); d.write("d/b.md", "1\n") },
			func(d *drive) { d.remove("d/a.md"); d.remove("d") }, nil, "", nil},
		{"someone's file in a new folder that was deleted with its parent", func(d *drive) { d.write("d/a.md", "1\n") },
			func(d *drive) {
				d.write("d/n/x.md", "2\n")
				d.as(bob).write("d/n/y.md", "bob\n")
				d.move("d", "e")
				d.remove("e")
			}, nil,
			"d/\nd/a.md \"1\\n\"\nd/n/\nd/n/y.md \"bob\\n\"\n", []string{"d/n"}},
		{"its place was taken later by a file that was edited too, beside a new folder that stays", func(d *drive) { d.write("a.md", "1\n") },
			func(d *drive) {
				d.move("a.md", "b.md")
				d.as(bob).write("a.md", "bob\n")
				d.write("n/m/x.md", "2\n")
				d.as(bob).write("n/m/y.md", "bob\n")
				d.write("a.md", "2\n")
			}, nil, "a.md \"bob\\n\"\nb.md \"1\\n\"\nn/\nn/m/\nn/m/y.md \"bob\\n\"\n", []string{"b.md", "n", "n/m"}},
		{"someone's file in a new folder, edited, then deleted with its renamed parent", func(d *drive) { d.write("d/a.md", lines(1, 9)) },
			func(d *drive) {
				d.write("d/n/x.md", "2\n")
				d.as(bob).move("d/a.md", "d/n/a.md")
				d.move("d", "c")
				d.write("c/n/a.md", lines(1, 9, "2", "robot"))
				d.remove("c")
			}, nil, fmt.Sprintf("d/\nd/n/\nd/n/a.md %q\n", lines(1, 9)), []string{"d/n"}},
		{"its folder was deleted later", func(d *drive) { d.write("d/a.md", "1\n"); d.write("b.md", "1\n") },
			func(d *drive) { d.remove("d/a.md"); d.write("b.md", "2\n") }, func(d *drive) { d.remove("d") }, "b.md \"1\\n\"\n", []string{"d/a.md"}},
		{"its place was taken later", func(d *drive) { d.write("a.md", "1\n"); d.write("b.md", "1\n") },
			func(d *drive) { d.remove("a.md"); d.write("b.md", "2\n") }, func(d *drive) { d.write("a.md", "bob\n") }, "a.md \"bob\\n\"\nb.md \"1\\n\"\n", []string{"a.md"}},
		{"its place was taken in other letters", func(d *drive) { d.write("a.md", "1\n"); d.write("b.md", "1\n") },
			func(d *drive) { d.remove("a.md"); d.write("b.md", "2\n") }, func(d *drive) { d.write("A.md", "bob\n") }, "A.md \"bob\\n\"\nb.md \"1\\n\"\n", []string{"a.md"}},
		{"already deleted later", func(d *drive) { d.write("a.md", "1\n") },
			func(d *drive) { d.write("a.md", "2\n"); d.write("b.md", "2\n") }, func(d *drive) { d.remove("a.md"); d.remove("b.md") }, "\n", nil},
		{"edits before and after someone else's", func(d *drive) { d.write("a.md", lines(1, 9)) },
			func(d *drive) {
				d.write("a.md", lines(1, 9, "2", "robot"))
				d.as(bob).write("a.md", lines(1, 9, "2", "robot", "5", "bob"))
				d.write("a.md", lines(1, 9, "2", "robot", "5", "bob", "8", "robot"))
			}, nil, fmt.Sprintf("a.md %q\n", lines(1, 9, "5", "bob")), nil},
		{"put back by hand later", func(d *drive) { d.write("a.md", "1\n") },
			func(d *drive) { d.write("a.md", "2\n") }, func(d *drive) { d.write("a.md", "1\n"); d.write("a.md", "2\n") }, "a.md \"2\\n\"\n", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDrive(t)
			c.before(d)
			before := d.tree()
			c.agent(d.as(robot))
			if c.later != nil {
				c.later(d.as(bob))
			}
			after := d.tree()
			result := d.undo(session)
			if c.want == "" {
				c.want = before
			}
			d.want(strings.TrimPrefix(c.want, "\n"))
			var left []string
			for _, step := range result.Left {
				left = append(left, step.Path)
			}
			if !slices.Equal(left, c.left) {
				t.Fatalf("left %v, want %v", result.Left, c.left)
			}
			if again := d.undo(session); len(again.Done) > 0 {
				t.Fatalf("a second undo did %v", again.Done)
			}
			if len(result.Commits) == 0 {
				return
			}
			d.undo(Selection{Seqs: result.Commits})
			d.want(after)
			d.undo(session)
			d.want(strings.TrimPrefix(c.want, "\n"))
		})
	}
}

func TestUndoSelection(t *testing.T) {
	d := newDrive(t)
	d.write("a.md", "1\n")
	first := d.as(robot).write("a.md", "2\n")
	d.as(robot).write("x/b.md", "2\n")
	other := robot
	other.User, other.Name = "u2", "Bob"

	if _, err := Undo(context.Background(), d, Selection{}, Options{}); api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("an empty selection: %v", err)
	}
	if _, err := Undo(context.Background(), d, Selection{Seqs: []int64{99}}, Options{}); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("a commit that is not there: %v", err)
	}
	d.undo(Selection{Session: "s1", Folder: "x"})
	d.want("a.md \"2\\n\"\n")
	d.undo(Selection{Seqs: []int64{first}})
	d.want("a.md \"1\\n\"\n")

	d.as(robot).write("a.md", "3\n")
	d.as(other).write("c.md", "3\n")
	if _, err := Undo(context.Background(), d, Selection{Session: "s1"}, Options{}); api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("a session of two people: %v", err)
	}
	d.undo(Selection{Session: "s1", User: "u2"})
	d.want("a.md \"3\\n\"\n")
	d.write("d.md", "4\n")
	d.undo(Selection{User: "u1", Label: "Claude Code"})
	d.want("a.md \"1\\n\"\nd.md \"4\\n\"\n")
}

func TestUndoIsLarge(t *testing.T) {
	d := newDrive(t)
	d.write("keep.md", "1\n")
	before := d.tree()
	agent := d.as(robot)
	for batch := range 3 {
		var ops []api.Op
		for i := range 600 {
			ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("f%d-%d.md", batch, i), Content: &api.Content{Size: 1, Inline: []byte("x")}})
		}
		agent.commit(ops...)
	}
	result, err := Undo(context.Background(), d, Selection{Session: "s1"}, Options{})
	if err != nil || len(result.Commits) != 2 || len(result.Done) != 1800 {
		t.Fatalf("%v, %d commits, %d done", err, len(result.Commits), len(result.Done))
	}
	d.want(before)
}

// racing changes the drive just before the undo commits.
type racing struct {
	api.Drive
	before func()
}

func (r *racing) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if r.before != nil {
		before := r.before
		r.before = nil
		before()
	}
	return r.Drive.Commit(ctx, req)
}

func TestUndoWhileOthersWrite(t *testing.T) {
	d := newDrive(t)
	d.write("a.md", lines(1, 9))
	d.write("gone.md", "old\n")
	d.as(robot).write("a.md", lines(1, 9, "2", "robot"))
	d.as(robot).write("n/x.md", "robot\n")
	d.as(robot).remove("gone.md")
	r := &racing{d, func() {
		d.as(bob).write("a.md", lines(1, 9, "2", "robot", "8", "bob"))
		d.as(bob).write("n/y.md", "bob\n")
		d.as(bob).write("gone.md", "new\n")
	}}
	if _, err := Undo(context.Background(), r, Selection{Session: "s1"}, Options{}); err != nil {
		t.Fatal(err)
	}
	d.want(fmt.Sprintf("a.md %q\ngone.md \"new\\n\"\nn/\nn/y.md \"bob\\n\"\n", lines(1, 9, "8", "bob")))
}

// act makes one random change and signs every line it writes.
func act(r *rand.Rand, d *drive, sign string, n int) {
	page, err := d.List(context.Background(), api.ListOptions{Recursive: true})
	if err != nil {
		d.Fatal(err)
	}
	folders := []string{""}
	for _, e := range page.Entries {
		if e.Kind == api.Folder {
			folders = append(folders, e.Path+"/")
		}
	}
	free := func() string {
		for i := 0; ; i++ {
			p := folders[r.IntN(len(folders))] + fmt.Sprintf("f%d.md", r.IntN(8+i))
			if _, err := d.Stat(context.Background(), p); err != nil {
				return p
			}
		}
	}
	if len(page.Entries) == 0 || r.IntN(5) == 0 {
		p := free()
		if r.IntN(3) == 0 {
			if inner := strings.TrimSuffix(p, ".md") + "/f0.md"; !slices.ContainsFunc(page.Entries, func(e api.Entry) bool { return e.Path == inner }) {
				p = inner
			}
		}
		text := ""
		for i := range 6 {
			text += fmt.Sprintf("%s %d.%d\n", sign, n, i)
		}
		d.commit(api.Op{Kind: api.OpPut, Path: p, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
		return
	}
	e := page.Entries[r.IntN(len(page.Entries))]
	switch k := r.IntN(10); {
	case k == 0:
		d.remove(e.Path)
	case k == 1:
		to := free()
		if !strings.HasPrefix(to, e.Path+"/") {
			d.move(e.Path, to)
		}
	case e.Kind == api.File:
		data, err := apitest.ReadAll(context.Background(), d, e.ID, e.Rev)
		if err != nil {
			d.Fatal(err)
		}
		all := strings.SplitAfter(string(data), "\n")
		all = all[:len(all)-1]
		i := r.IntN(len(all) + 1)
		line := fmt.Sprintf("%s %d\n", sign, n)
		switch {
		case i == len(all) || r.IntN(3) == 0:
			all = slices.Insert(all, i, line)
		case r.IntN(3) == 0:
			all = slices.Delete(all, i, i+1)
		default:
			all[i] = line
		}
		d.write(e.Path, strings.Join(all, ""))
	}
}

// TestUndoKeepsOthersWork runs random days of an agent and a person, undoes the
// agent, and checks every line anyone wrote.
func TestUndoKeepsOthersWork(t *testing.T) { randomDays(t, "BONITO_TEST_DAYS", 1500, newDrive) }

func TestUndoOnTheRealStore(t *testing.T) { randomDays(t, "BONITO_TEST_REAL_DAYS", 40, realDrives(t)) }

func randomDays(t *testing.T, variable string, days int, newDrive func(*testing.T) *drive) {
	if testing.Short() {
		days /= 8
	}
	if more, err := strconv.Atoi(os.Getenv(variable)); err == nil {
		days = more
	}
	clean, left := 0, 0
	for day := range days {
		if one := os.Getenv("BONITO_TEST_DAY"); one != "" && one != fmt.Sprint(day) {
			continue
		}
		r := rand.New(rand.NewPCG(5, uint64(day)))
		d := newDrive(t)
		for n := range 4 {
			act(r, d, "base", n)
		}
		people := []*drive{d.as(robot), d.as(bob)}
		for n := range 3 + r.IntN(10) {
			who := r.IntN(2)
			act(r, people[who], []string{"robot", "bob"}[who], n)
		}
		page, err := d.History(context.Background(), api.HistoryOptions{Session: "s1", Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Changes) == 0 {
			continue
		}
		before := d.tree()
		result := d.undo(Selection{Session: "s1"})
		after := d.tree()
		seen := func(tree, sign string) []string {
			var found []string
			for _, text := range strings.Split(tree, "\n") {
				_, quoted, _ := strings.Cut(text, " ")
				for _, line := range strings.Split(strings.Trim(quoted, `"`), `\n`) {
					if strings.HasPrefix(line, sign+" ") {
						found = append(found, line)
					}
				}
			}
			slices.Sort(found)
			return found
		}
		fail := func(what string) {
			d.log()
			t.Fatalf("day %d: %s\nbefore\n%s\nafter\n%s\ndone %v\nleft %v", day, what, before, after, result.Done, result.Left)
		}
		for _, line := range seen(before, "bob") {
			if !slices.Contains(seen(after, "bob"), line) {
				fail("lost " + line)
			}
		}
		if len(result.Left) == 0 {
			clean++
			if rest := seen(after, "robot"); len(rest) > 0 {
				fail(fmt.Sprint("kept ", rest))
			}
		} else {
			left++
		}
		if again := d.undo(Selection{Session: "s1"}); len(again.Done) > 0 {
			fail(fmt.Sprint("a second undo did ", again.Done))
		}
		if len(result.Commits) > 0 {
			if back := d.undo(Selection{Seqs: result.Commits}); d.tree() != before {
				fail(fmt.Sprintf("undoing the undo gave\n%s\n%v", d.tree(), back))
			}
		}
	}
	t.Logf("%d clean, %d with something left", clean, left)
	if clean < days/4 {
		t.Fatalf("only %d clean undos", clean)
	}
}
