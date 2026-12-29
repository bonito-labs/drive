package web_test

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

func node(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	return path
}

func TestJS(t *testing.T) {
	bin := node(t)
	files, err := filepath.Glob("test/*.test.js")
	if err != nil || len(files) == 0 {
		t.Fatalf("no JavaScript tests: %v", err)
	}
	out, err := exec.Command(bin, append([]string{"--test"}, files...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("node --test: %v\n%s", err, out)
	}
}

const parityScript = `
import { readFileSync } from "node:fs";
import { isLocal } from "./static/lib/kinds.js";
import { globForSearch } from "./static/lib/format.js";
import { contentID } from "./static/lib/sha256.js";
const input = JSON.parse(readFileSync(0, "utf8"));
process.stdout.write(JSON.stringify({
  local: input.paths.map(isLocal),
  globs: input.searches.map(globForSearch),
  ids: await Promise.all(input.contents.map((c) => contentID(c.size, c.blocks))),
}));
`

type content struct {
	Size   int64    `json:"size"`
	Blocks []string `json:"blocks"`
}

type parity struct {
	Local []bool
	Globs []string
	IDs   []string
}

func runParity(t *testing.T, bin string, paths, searches []string, contents []content) (got parity) {
	t.Helper()
	input, err := json.Marshal(map[string]any{"paths": paths, "searches": searches, "contents": contents})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--input-type=module", "-e", parityScript)
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// The browser copies of server rules must give the server's answers.
func TestJSMatchesGo(t *testing.T) {
	bin := node(t)
	paths := []string{
		"a.txt", ".git", "a/.GIT/b", ".g\u0130t", ".gitignore", "x/node_modules/y", "Target", "targets",
		".env", ".ENV.local", ".env.example", ".Env.Example", "a/._x", ".NFS1", ".nfs1", "Thumbs.db",
		"desktop.ini", ".DS_Store", "__pycache__", "venv", ".venv", "constructor", "__proto__", "",
		"\u212A", ".env.\u0130", "des\u212Atop.ini",
		".git.", ".GIT ", "git~1", ".git::$INDEX_ALLOCATION", ".g\u200cit", "\ufeff.hg", `x\.git`, ".\u017fvn", ".bzr", "a/JJ~1/b", ".gitattributes", "git~2",
	}
	searches := []string{
		"plan", "a*b", "what?", "[1]", "]", "[", "a-b", "^x", "!x", `back\slash`, "(a|b)+.{2}$",
		"Ünïcode", "Σίσυφος", "straße", "k", "s", "a b", "*", "**", "[[:alpha:]]", "😀", "dir/file",
	}
	contents := []content{{0, []string{}}, {1, []string{api.HashBlock([]byte("a"))}}}
	for _, size := range []int64{api.BlockSize + 1, 1<<32 - 1, 1 << 32, 1<<32 + 5, 1<<53 - 1, 1 << 53} {
		contents = append(contents, content{size, []string{api.HashBlock([]byte("x")), api.HashBlock([]byte("y"))}})
	}

	got := runParity(t, bin, paths, searches, contents)

	for i, p := range paths {
		if want := names.Local(p); got.Local[i] != want {
			t.Errorf("isLocal(%q) = %v, want %v", p, got.Local[i], want)
		}
	}
	for i, c := range contents {
		if want := api.ContentID(c.Size, c.Blocks); got.IDs[i] != want {
			t.Errorf("contentID(%d) = %s, want %s", c.Size, got.IDs[i], want)
		}
	}

	others := []string{"", "x", "plan", "ab", "a b", "Σ", "1", "abc.txt"}
	for i, search := range searches {
		re, err := names.Glob(got.Globs[i])
		if err != nil {
			t.Errorf("glob for %q: %v", search, err)
			continue
		}
		for _, name := range []string{search, strings.ToUpper(search), strings.ToLower(search)} {
			if !re.MatchString("top/pre " + name + " post.md") {
				t.Errorf("glob %q for %q misses %q", got.Globs[i], search, name)
			}
		}
		for _, name := range others {
			if !strings.Contains(strings.ToLower(name), strings.ToLower(search)) && re.MatchString(name) {
				t.Errorf("glob %q for %q matches %q", got.Globs[i], search, name)
			}
		}
	}
	// Random text, to catch a special character left unescaped.
	alphabet := []rune(`abAB*?[]{}()^$.+-!\|:=`)
	r := rand.New(rand.NewPCG(1, 2))
	var random []string
	for range 300 {
		word := make([]rune, 1+r.IntN(8))
		for i := range word {
			word[i] = alphabet[r.IntN(len(alphabet))]
		}
		random = append(random, string(word))
	}
	got = runParity(t, bin, []string{}, random, []content{})
	for i, search := range random {
		re, err := names.Glob(got.Globs[i])
		if err != nil {
			t.Errorf("glob for %q: %v", search, err)
			continue
		}
		if !re.MatchString("x" + strings.ToUpper(search) + "y") {
			t.Errorf("glob %q misses %q", got.Globs[i], search)
		}
		if other := random[(i+1)%len(random)]; re.MatchString(other) != strings.Contains(strings.ToLower(other), strings.ToLower(search)) {
			t.Errorf("glob %q for %q is wrong about %q", got.Globs[i], search, other)
		}
	}
}
