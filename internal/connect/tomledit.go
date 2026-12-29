package connect

import (
	"bytes"
	"slices"
	"strings"
)

const tomlRoot = "mcp_servers"

type tomlDoc struct {
	data  []byte
	stmts []tomlStmt
	tree  map[string]any
}

// tomlScalar keeps a number, date or true as written.
type tomlScalar string

func parseTOMLDoc(data []byte) (document, error) {
	p, err := parseTOML(data)
	if err != nil {
		return nil, err
	}
	d := &tomlDoc{data: data, stmts: p.stmts, tree: map[string]any{}}
	for _, s := range p.stmts {
		if s.path[0] == tomlRoot {
			switch {
			case len(s.path) == 1 && !s.header:
				return nil, errAt(data, s.start, "mcp_servers is written as one value; make it a [mcp_servers.name] table first")
			case len(s.path) > 1 && strings.HasPrefix(s.path[1], inArray):
				return nil, errAt(data, s.start, "mcp_servers must be a table, not an array of tables")
			}
		}
		if s.header {
			d.put(s.path, map[string]any{})
		} else {
			d.put(s.path, d.decode(s.val))
		}
	}
	return d, nil
}

func (d *tomlDoc) put(path []string, v any) {
	m := d.tree
	for _, k := range path[:len(path)-1] {
		child, ok := m[k].(map[string]any)
		if !ok {
			child = map[string]any{}
			m[k] = child
		}
		m = child
	}
	last := path[len(path)-1]
	if _, table := v.(map[string]any); table {
		if _, ok := m[last].(map[string]any); ok && len(v.(map[string]any)) == 0 {
			return
		}
	}
	m[last] = v
}

func (d *tomlDoc) decode(v *tomlValue) any {
	switch v.kind {
	case '"':
		return v.str
	case '[':
		list := []any{}
		for _, c := range v.items {
			list = append(list, d.decode(c))
		}
		return list
	case '{':
		sub := &tomlDoc{data: d.data, tree: map[string]any{}}
		for _, pair := range v.pairs {
			sub.put(pair.keys, d.decode(pair.val))
		}
		return sub.tree
	}
	return tomlScalar(d.data[v.start:v.end])
}

func (d *tomlDoc) entry(name string) (any, bool) {
	servers, _ := d.tree[tomlRoot].(map[string]any)
	v, ok := servers[name]
	return v, ok
}

func (d *tomlDoc) mine(s tomlStmt, name string) bool {
	return len(s.path) >= 2 && s.path[0] == tomlRoot && s.path[1] == name
}

func (d *tomlDoc) text(name string) string {
	var b strings.Builder
	for _, s := range d.stmts {
		if d.mine(s, name) {
			b.Write(d.data[s.start:s.end])
		}
	}
	return b.String()
}

func (d *tomlDoc) others(name string) any {
	sub, err := parseTOMLDoc(d.data)
	if err != nil {
		return nil
	}
	tree := sub.(*tomlDoc).tree
	strip(tree, []string{tomlRoot, name})
	return tree
}

func (d *tomlDoc) remove(name string, _ int) []edit {
	var out []edit
	last := 0
	for _, s := range d.stmts {
		if !d.mine(s, name) {
			continue
		}
		start := s.start
		// Take the blank line that set a table apart.
		if s.header && start > 3 {
			prev := lineStart(d.data, start-1)
			if prev >= last && len(bytes.TrimSpace(d.data[prev:start])) == 0 {
				start = prev
			}
		}
		out = append(out, edit{start, s.end, ""})
		last = s.end
	}
	return out
}

func (d *tomlDoc) set(name string, want []field, owned []string) ([]edit, int, error) {
	nl := newline(d.data)
	value := slices.Clone(want)
	// Keep what the person added to the entry.
	var walk func(rel []string, v *tomlValue) error
	walk = func(rel []string, v *tomlValue) error {
		if len(rel) > 0 && slices.Contains(owned, rel[0]) {
			return nil
		}
		if len(rel) == 0 && v.kind == '{' {
			for _, pair := range v.pairs {
				if err := walk(pair.keys, pair.val); err != nil {
					return err
				}
			}
			return nil
		}
		parts := make([]string, len(rel))
		for i, k := range rel {
			if strings.HasPrefix(k, inArray) {
				return errAt(d.data, v.start, "cannot keep an array of tables inside the entry; remove it and try again")
			}
			parts[i] = tomlKey(k)
		}
		value = append(value, field{strings.Join(parts, "."), raw(d.data[v.start:v.end])})
		return nil
	}
	insertAt := -1
	var edits []edit
	for i, s := range d.stmts {
		if !d.mine(s, name) {
			continue
		}
		if len(edits) == 0 && s.header {
			insertAt = i
		}
		edits = append(edits, edit{s.start, s.end, ""})
		if !s.header {
			if err := walk(s.path[2:], s.val); err != nil {
				return nil, 0, err
			}
		}
	}

	head := tomlRoot + "." + tomlKey(name)
	var main, subs strings.Builder
	main.WriteString("[" + head + "]" + nl)
	for _, f := range value {
		if env, ok := f.value.(map[string]string); ok {
			subs.WriteString(nl + "[" + head + "." + f.key + "]" + nl)
			for _, k := range sortedKeys(env) {
				subs.WriteString(tomlKey(k) + " = " + tomlText(env[k]) + nl)
			}
			continue
		}
		k := f.key
		main.WriteString(k + " = " + tomlText(f.value) + nl)
	}
	block := main.String() + subs.String()

	if insertAt >= 0 {
		edits[0].text = block
		return edits, 0, nil
	}
	prefix := ""
	if body := bytes.TrimPrefix(d.data, []byte("\ufeff")); len(body) > 0 {
		if !bytes.HasSuffix(body, []byte("\n")) {
			prefix = nl + nl
		} else if !bytes.HasSuffix(body, []byte("\n"+nl)) {
			prefix = nl
		}
	}
	end := edit{len(d.data), len(d.data), prefix + block}
	if n := len(edits); n > 0 && edits[n-1].end == len(d.data) {
		edits[n-1].text = block
		return edits, 0, nil
	}
	return append(edits, end), 0, nil
}

func sortedKeys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func tomlKey(k string) string {
	if m := bareKey.FindString(k); m == k && k != "" {
		return k
	}
	return tomlText(k)
}

func tomlText(v any) string {
	switch v := v.(type) {
	case raw:
		return string(v)
	case string:
		// A JSON string is a TOML basic string, but for DEL.
		return strings.ReplaceAll(jsonText(v), "\x7f", `\u007F`)
	case []string:
		parts := make([]string, len(v))
		for i, s := range v {
			parts[i] = tomlText(s)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case inline:
		var parts []string
		for _, k := range sortedKeys(v) {
			parts = append(parts, tomlKey(k)+" = "+tomlText(v[k]))
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	}
	return jsonText(v)
}
