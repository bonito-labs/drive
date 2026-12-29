package merge

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// thing is a value to compare merges with: a string, a map, or a list of them.
type thing any

func grow(r *rand.Rand, depth int) thing {
	switch {
	case depth > 0 && r.IntN(3) == 0:
		all := []thing{}
		for range r.IntN(5) {
			all = append(all, grow(r, 0))
		}
		return all
	case depth > 0 && r.IntN(2) == 0:
		m := map[string]thing{}
		for range r.IntN(5) {
			m[fmt.Sprint("k", r.IntN(12))] = grow(r, depth-1)
		}
		return m
	}
	return []string{"x", "two words", "7", "true", "", "# hash", "a: b", "- c", "é", "line\nbreak\n", "\"q\"", "it's", "[z]", " lead"}[r.IntN(14)] + fmt.Sprint(r.IntN(50))
}

func mutate(r *rand.Rand, v thing, depth int) thing {
	switch v := v.(type) {
	case map[string]thing:
		out := map[string]thing{}
		for k, child := range v {
			out[k] = child
		}
		keys := sortedKeys(out)
		if len(keys) == 0 || r.IntN(4) == 0 {
			out[fmt.Sprint("k", r.IntN(12))] = grow(r, depth-1)
		} else if k := keys[r.IntN(len(keys))]; r.IntN(5) == 0 {
			delete(out, k)
		} else {
			out[k] = mutate(r, out[k], depth-1)
		}
		return out
	case []thing:
		i := r.IntN(len(v) + 1)
		if i == len(v) || r.IntN(3) == 0 {
			return slices.Insert(slices.Clone(v), i, grow(r, 0))
		}
		out := slices.Clone(v)
		if r.IntN(3) == 0 {
			return slices.Delete(out, i, i+1)
		}
		out[i] = grow(r, 0)
		return out
	}
	return grow(r, depth)
}

func sortedKeys(m map[string]thing) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// check compares a merge with the rule for every path: whoever changed it wins.
func check(path string, base, ours, theirs, got thing) error {
	same := func(a, b thing) bool { return fmt.Sprintf("%#v", a) == fmt.Sprintf("%#v", b) }
	switch {
	case same(ours, theirs), same(theirs, base):
		if !same(got, ours) {
			return fmt.Errorf("%s: got %#v, want ours %#v", path, got, ours)
		}
		return nil
	case same(ours, base):
		if !same(got, theirs) {
			return fmt.Errorf("%s: got %#v, want theirs %#v", path, got, theirs)
		}
		return nil
	}
	b, bOK := base.(map[string]thing)
	o, oOK := ours.(map[string]thing)
	t, tOK := theirs.(map[string]thing)
	g, gOK := got.(map[string]thing)
	if bOK && oOK && tOK && gOK {
		for _, k := range sortedKeys(g) {
			_, inO := o[k]
			_, inT := t[k]
			if !inO && !inT {
				return fmt.Errorf("%s/%s came from nowhere", path, k)
			}
		}
		for k := range b {
			if err := check(path+"/"+k, b[k], o[k], t[k], g[k]); err != nil {
				return err
			}
		}
		for _, side := range []map[string]thing{o, t} {
			for k := range side {
				if err := check(path+"/"+k, b[k], o[k], t[k], g[k]); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if _, ok := got.([]thing); ok {
		if strings.Contains(fmt.Sprint(base, ours, theirs), "\n") {
			return nil // items of several lines touch less than items here
		}
		var words [4][]string
		for i, v := range []thing{base, ours, theirs, got} {
			all, ok := v.([]thing)
			if !ok {
				return fmt.Errorf("%s: not lists", path)
			}
			for _, w := range all {
				words[i] = append(words[i], "- "+w.(string)) // none is indented
			}
		}
		if want, ok := mergeLines(words[0], words[1], words[2]); !ok || !slices.Equal(want, words[3]) {
			return fmt.Errorf("%s: got list %q, want %q", path, words[3], want)
		}
		return nil
	}
	return fmt.Errorf("%s: both changed it: %#v %#v, got %#v", path, ours, theirs, got)
}

func values(v any) thing {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]thing{}
		for k, child := range v {
			out[k] = values(child)
		}
		return out
	case []any:
		out := []thing{}
		for _, child := range v {
			out = append(out, values(child))
		}
		return out
	}
	return v
}

func TestRandomTrees(t *testing.T) {
	r := rand.New(rand.NewPCG(4, 4))
	for _, f := range []struct {
		name  string
		write func(thing) ([]byte, error)
		read  func([]byte, any) error
	}{
		{"x.json", func(v thing) ([]byte, error) {
			if r.IntN(2) == 0 {
				return json.Marshal(v)
			}
			return json.MarshalIndent(v, "", "  ")
		}, json.Unmarshal},
		{"x.yaml", func(v thing) ([]byte, error) { return yaml.Marshal(v) }, yaml.Unmarshal},
	} {
		merged := 0
		for range rounds(15000) {
			var base thing = map[string]thing{}
			for range 5 {
				base = mutate(r, base, 3)
			}
			ours, theirs := base, base
			for range 1 + r.IntN(2) {
				ours, theirs = mutate(r, ours, 3), mutate(r, theirs, 3)
			}
			var texts [3][]byte
			for i, v := range []thing{base, ours, theirs} {
				var err error
				if texts[i], err = f.write(v); err != nil {
					t.Fatal(err)
				}
			}
			got, ok := Merge(f.name, texts[0], texts[1], texts[2])
			back, backOK := Merge(f.name, texts[0], texts[2], texts[1])
			show := fmt.Sprintf("base\n%s\nours\n%s\ntheirs\n%s\ngot\n%s", texts[0], texts[1], texts[2], got)
			if ok != backOK || string(got) != string(back) {
				t.Fatalf("not symmetric\n%s\nback\n%s", show, back)
			}
			if !ok {
				continue
			}
			merged++
			var result any
			if err := f.read(got, &result); err != nil {
				t.Fatalf("%v\n%s", err, show)
			}
			if err := check("", base, ours, theirs, values(result)); err != nil {
				t.Fatalf("%v\n%s", err, show)
			}
			if again, ok := Merge(f.name, texts[0], got, texts[2]); ok && string(again) != string(got) {
				t.Fatalf("merging again changed it\n%s\nthen\n%s", show, again)
			}
		}
		if merged < rounds(500) {
			t.Fatalf("%s: only %d merges", f.name, merged)
		}
		t.Logf("%s: %d merges", f.name, merged)
	}
}

// TestTableCells checks every cell of random keyed merges against the rule for one cell.
func TestTableCells(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 3))
	type sheet struct {
		names, ids []string
		cells      map[string]string
	}
	text := func(s sheet) string {
		out := "id," + strings.Join(s.names, ",") + "\n"
		for _, id := range s.ids {
			out += id
			for _, name := range s.names {
				out += "," + s.cells[id+"/"+name]
			}
			out += "\n"
		}
		return out
	}
	change := func(s sheet) sheet {
		s = sheet{slices.Clone(s.names), slices.Clone(s.ids), maps.Clone(s.cells)}
		for range 1 + r.IntN(3) {
			switch r.IntN(6) {
			case 0:
				id := fmt.Sprint(20 + r.IntN(30))
				if !slices.Contains(s.ids, id) {
					s.ids = slices.Insert(s.ids, r.IntN(len(s.ids)+1), id)
					for _, name := range s.names {
						s.cells[id+"/"+name] = fmt.Sprint("v", r.IntN(1000))
					}
				}
			case 1:
				if len(s.ids) > 1 {
					i := r.IntN(len(s.ids))
					s.ids = slices.Delete(s.ids, i, i+1)
				}
			case 2:
				if r.IntN(4) == 0 {
					name := fmt.Sprint("n", r.IntN(9))
					if !slices.Contains(s.names, name) {
						s.names = append(s.names, name)
						for _, id := range s.ids {
							s.cells[id+"/"+name] = fmt.Sprint("v", r.IntN(1000))
						}
					}
				}
			default:
				s.cells[s.ids[r.IntN(len(s.ids))]+"/"+s.names[r.IntN(len(s.names))]] = fmt.Sprint("v", r.IntN(1000))
			}
		}
		return s
	}
	merged := 0
	for range rounds(40000) {
		base := sheet{names: []string{"a", "b", "c"}, cells: map[string]string{}}
		for i := range 1 + r.IntN(6) {
			base.ids = append(base.ids, fmt.Sprint(i+1))
			for _, name := range base.names {
				base.cells[fmt.Sprint(i+1, "/", name)] = fmt.Sprint("v", r.IntN(1000))
			}
		}
		ours, theirs := change(base), change(base)
		got, ok := Merge("x.csv", []byte(text(base)), []byte(text(ours)), []byte(text(theirs)))
		back, backOK := Merge("x.csv", []byte(text(base)), []byte(text(theirs)), []byte(text(ours)))
		if ok != backOK || string(got) != string(back) {
			t.Fatalf("not symmetric\n%s\n%s\n%s\n%s\n%s", text(base), text(ours), text(theirs), got, back)
		}
		if !ok {
			continue
		}
		merged++
		var result [][]string
		for row := range strings.SplitSeq(strings.TrimSpace(string(got)), "\n") {
			result = append(result, strings.Split(row, ","))
		}
		found := map[string]string{}
		for _, row := range result[1:] {
			for c, name := range result[0] {
				if name != "id" {
					found[row[0]+"/"+name] = row[c]
				}
			}
		}
		live := func(s sheet, id, name string) string {
			if !slices.Contains(s.ids, id) || !slices.Contains(s.names, name) {
				return ""
			}
			return s.cells[id+"/"+name]
		}
		for _, id := range slices.Concat(base.ids, ours.ids, theirs.ids) {
			for _, name := range slices.Concat(base.names, ours.names, theirs.names) {
				want, ok := choose(live(base, id, name), live(ours, id, name), live(theirs, id, name))
				if !ok || found[id+"/"+name] != want {
					t.Fatalf("cell %s/%s is %q, want %q\nbase\n%sours\n%stheirs\n%sgot\n%s", id, name, found[id+"/"+name], want, text(base), text(ours), text(theirs), got)
				}
			}
		}
		if again, ok := Merge("x.csv", []byte(text(base)), got, []byte(text(theirs))); ok && string(again) != string(got) {
			t.Fatalf("merging again changed it\nbase\n%sours\n%stheirs\n%sgot\n%sthen\n%s", text(base), text(ours), text(theirs), got, again)
		}
	}
	if merged < rounds(5000) {
		t.Fatalf("only %d merges", merged)
	}
}
