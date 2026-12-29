package merge

import (
	"strings"
	"testing"
)

func TestPackageScripts(t *testing.T) {
	const base = `{
  "scripts": {
    "build": "tsc",
    "test": "vitest"
  },
  "dependencies": {
    "react": "^18.2.0",
    "zod": "^3.22.0"
  }
}
`
	build := swap(base, `"vitest"`, `"vitest",
    "prebuild": "npm run test"`)
	test := swap(base, `"vitest"`, `"vitest",
    "pretest": "npm run build"`)
	first := swap(base, `"build":`, `"pretest": "npm run build",
    "build":`)
	for _, c := range []struct{ what, file, other string }{
		{"hooks at the same place", "package.json", test},
		{"hooks on separate lines", "ui/package.json", first},
	} {
		t.Run(c.what, func(t *testing.T) {
			v := versions{base, build, c.other}
			if got, ok := checkMerge(t, c.file, v); ok {
				t.Fatalf("combined hooks that call each other:\n%s", got)
			}
			if why := checkWhy(t, c.file, v); !strings.Contains(why, "scripts") {
				t.Fatalf("reason for conflict: %q", why)
			}
		})
	}
	t.Run("matching scripts with independent dependencies", func(t *testing.T) {
		dep := func(text string) string {
			return swap(text, `"react":`, `"axios": "^1.6.0",
    "react":`)
		}
		both(t, "package.json", base, swap(build, "^3.22.0", "^3.23.0"), dep(build), dep(swap(build, "^3.22.0", "^3.23.0")))
	})
	t.Run("script and dependency", func(t *testing.T) {
		dep := func(text string) string { return swap(text, "^3.22.0", "^3.23.0") }
		if got, ok := checkMerge(t, "package.json", versions{base, build, dep(base)}); !ok || got != dep(build) {
			t.Fatalf("lost an independent change:\n%s", got)
		}
	})
}

// Entry points name one another's files, and the first condition that fits is
// taken, so all of them come from one side.
func TestEntryPoints(t *testing.T) {
	const base = `{
  "main": "dist/index.js",
  "exports": {
    ".": {
      "import": "./dist/index.mjs",
      "browser": "./dist/web.js",
      "default": "./dist/index.js"
    }
  },
  "scripts": {
    "build": "tsup src/index.ts",
    "test": "vitest run"
  },
  "description": "Server"
}
`
	main := swap(base, `"main": "dist/index.js"`, `"main": "dist/index.cjs"`)
	start := swap(base, `"vitest run"`, `"vitest run",
    "start": "node dist/index.js"`)
	first := swap(base, `      "import"`, `      "node": "./dist/node.mjs",
      "import"`)
	moved := swap(base, `      "browser": "./dist/web.js",
`, "", `      "import"`, `      "browser": "./dist/web.js",
      "import"`)
	last := swap(base, `      "default"`, `      "require": "./dist/index.cjs",
      "default"`)
	text := func(s string) string { return swap(s, "Server", "The server") }
	for _, c := range []struct{ what, ours, theirs, want string }{
		{"a script uses the old main file", main, start, ""},
		{"a condition above hides a new one", first, last, ""},
		{"a moved condition hides a new one", moved, last, ""},
		{"a condition and a text", first, text(base), text(first)},
		{"both changed the main file", main, swap(main, "tsup src", "tsup --clean src"), swap(main, "tsup src", "tsup --clean src")},
	} {
		t.Run(c.what, func(t *testing.T) { both(t, "package.json", base, c.ours, c.theirs, c.want) })
	}
}
