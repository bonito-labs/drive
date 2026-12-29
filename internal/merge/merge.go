// Package merge combines two edits of the same file when the result is certain.
//
// It merges lines as git does and refuses where git refuses, apart from what two
// writers added at the end of one log: see extras.go. A few checks refuse more:
// see checks.go.
package merge

import (
	"bytes"
	"path"
	"strings"
	"unicode/utf8"
)

const (
	// MaxSize is the largest version that is merged.
	MaxSize = 4 << 20

	maxLines = 250_000     // in one version
	maxLine  = 1 << 20     // bytes, where lines are looked into
	maxWork  = 600_000_000 // steps of about a nanosecond in one call
	hugeSize = 256 << 10   // all versions together
)

// turns keeps many large merges at once from using up the memory.
var turns = make(chan struct{}, 2)

// Can reports whether a file with this name and size could be merged at all, so
// that a caller need not read the content of one that cannot.
func Can(name string, size int64) bool { return size <= MaxSize && kindOf(name) != nil }

// Merge combines ours and theirs, both edited from base. It reports false when
// a person has to choose. Ours is what is saved already.
func Merge(name string, base, ours, theirs []byte) ([]byte, bool) {
	merged, why := merge(name, base, ours, theirs)
	return merged, why == ""
}

// Why says in one short sentence what kept two versions from being merged, or "" if they merge.
func Why(name string, base, ours, theirs []byte) string {
	_, why := merge(name, base, ours, theirs)
	return why
}

const (
	tooLarge = "The file is too large to be merged."
	broken   = "The file could not be merged."
)

type side int

const (
	inBase side = iota
	inOurs
	inTheirs
)

// versions are base, ours and theirs.
type versions [3]string

func merge(name string, base, ours, theirs []byte) (merged []byte, why string) {
	return mergeInto(name, base, ours, theirs, nil)
}

// mergeInto does not stop at a conflict if parts is set; see Partial.
func mergeInto(name string, base, ours, theirs []byte, parts *parts) (merged []byte, why string) {
	switch {
	case bytes.Equal(ours, theirs), bytes.Equal(base, theirs):
		return ours, ""
	case bytes.Equal(base, ours):
		return theirs, ""
	}
	k := kindOf(name)
	if k == nil {
		return nil, "Files of this kind are not merged."
	}
	size := len(base) + len(ours) + len(theirs)
	for _, text := range [][]byte{base, ours, theirs} {
		switch {
		case len(text) > k.most || bytes.Count(text, []byte("\n")) > maxLines:
			return nil, tooLarge
		case !utf8.Valid(text) || bytes.IndexByte(text, 0) >= 0:
			return nil, "The file is not text, so it is not merged."
		}
	}
	if size > hugeSize {
		turns <- struct{}{}
		defer func() { <-turns }()
	}
	defer func() {
		switch r := recover(); r.(type) {
		case nil:
		case tooMuch:
			merged, why = nil, tooLarge
		default: // a mistake in here must not stop a server
			merged, why = nil, broken
		}
	}()
	j := &job{kind: k, left: maxWork, partial: parts != nil}
	j.spend(size)
	mark, v := versions{string(base), string(ours), string(theirs)}.mark()
	join := j.cut(v)
	if why = j.weave(); why != "" {
		return nil, why
	}
	texts := make([]string, len(j.out))
	for i, l := range j.out {
		texts[i] = l.text
	}
	if parts != nil {
		if !j.separable(j.reverted, j.stayed) {
			return nil, "The edits depend on each other."
		}
		parts.ours, parts.kept = []byte(mark+join(j.without())), j.spans
	} else if why = j.check(texts); why != "" {
		return nil, why
	}
	return []byte(mark + join(j.out)), ""
}

// tooMuch ends a call that has used up its work.
type tooMuch struct{}

func (j *job) spend(steps int) {
	if j.left -= steps; j.left < 0 {
		panic(tooMuch{})
	}
}

// choose picks the side that changed a value. It is false if both did, differently.
func choose[T comparable](base, ours, theirs T) (T, bool) {
	switch {
	case ours == theirs, theirs == base:
		return ours, true
	case ours == base:
		return theirs, true
	}
	return base, false
}

const byteOrderMark = "\xEF\xBB\xBF"

// mark takes off a byte order mark that all versions have.
func (v versions) mark() (string, versions) {
	for _, text := range v {
		if !strings.HasPrefix(text, byteOrderMark) {
			return "", v
		}
	}
	for i := range v {
		v[i] = v[i][len(byteOrderMark):]
	}
	return byteOrderMark, v
}

// family says what the lines of a file are.
type family int

const (
	code     family = iota
	markup          // XML and HTML
	settings        // one per line, in sections
	pins            // one package per line
	prose           // text for people, which may have titles
	table           // rows of cells
	records         // one JSON value per line
	data            // a tree
)

type kind struct {
	family family
	most   int                             // bytes in one version
	title  func(line string) (level int)   // of formats with titles of their own
	parse  func(text string) (*node, bool) // for data
	valid  func(text string) bool          // whether the result can be read
	names  func(line string) []string      // what a line names; see names.go
	commas string                          // that may separate cells
	format string                          // of data or Markdown
	whole  []string                        // top-level keys whose values must all come from one side
	cost   int                             // steps to parse a byte
}

func kindOf(name string) *kind {
	name = strings.ToLower(name)
	folder, name := path.Base(path.Dir(name)), path.Base(name)
	ext := path.Ext(name)
	if k, ok := byName[name]; ok {
		return k
	}
	// Lock files say how other parts of themselves look. Merged line by line they
	// can be well formed and wrong.
	for _, word := range strings.FieldsFunc(strings.TrimSuffix(name, ext), func(r rune) bool { return r == '-' || r == '.' || r == '_' }) {
		if word == "lock" || word == "lockfile" || word == "shrinkwrap" {
			return nil
		}
	}
	if ext == ".txt" && (strings.Contains(name, "requirements") || strings.Contains(name, "constraints") || folder == "requirements") {
		return byName["requirements.txt"]
	}
	return byExtension[ext]
}

var (
	byName      = map[string]*kind{}
	byExtension = map[string]*kind{}
)

func register(k kind, extensions string) *kind {
	if k.most == 0 {
		k.most = MaxSize
	}
	for extension := range strings.FieldsSeq(extensions) {
		byExtension["."+extension] = &k
	}
	return &k
}

func init() {
	register(kind{family: prose, title: headingMark("#"), format: "markdown"}, "md markdown mdown mkd mdx qmd rmd")
	notes := register(kind{family: prose, title: headingMark("#")}, "txt text rst log")
	register(kind{family: prose, title: headingMark("=")}, "adoc asciidoc wiki")
	register(kind{family: prose, title: headingMark("*")}, "org")
	register(kind{family: prose, title: textileTitle}, "textile")
	register(kind{family: prose, title: texTitle}, "tex bib")
	for name := range strings.FieldsSeq(`readme license licence copying authors contributors changelog changes history news notice todo notes`) {
		byName[name] = notes
	}
	program := register(kind{family: code, names: codeNames}, `go py pyi rb pl pm php lua r jl js mjs cjs jsx ts mts cts tsx vue svelte astro java kt kts scala groovy gradle
		c h cc cpp cxx hh hpp hxx m mm swift cs fs fsx vb rs zig nim d dart ex exs erl hrl hs lhs elm ml mli clj cljs cljc edn lisp el scm rkt
		sh bash zsh fish ps1 bat cmd awk sed sql graphql gql proto thrift prisma
		css scss sass less styl hbs mustache ejs erb jinja jinja2 j2 tmpl liquid pug
		gitignore gitattributes gitmodules dockerignore npmignore eslintignore prettierignore
		tf tfvars hcl nix cmake mk mak make bzl bazel dockerfile rego cue dhall http rest`)
	for name := range strings.FieldsSeq(`makefile gnumakefile dockerfile containerfile justfile procfile jenkinsfile vagrantfile rakefile gemfile brewfile codeowners
		build workspace cmakelists.txt robots.txt`) {
		byName[name] = program
	}
	register(kind{family: settings, names: settingNames, title: sectionTitle}, "ini cfg conf env editorconfig properties")
	byName["requirements.txt"] = register(kind{family: pins, names: matches(`^\s*([A-Za-z0-9][\w.-]*)(?:\s*\[[^\]]*\])?\s*(?:[=~!<>]=|[<>@])`)}, "")
	byName["go.mod"] = register(kind{family: pins, names: matches(`^\s*(?:require\s+|replace\s+)?([\w./~-]+)\s+(?:v\d|=>)`)}, "")
	register(kind{family: markup, names: elementNames}, "html htm")
	register(kind{family: markup, names: elementNames, valid: validXML, most: 2 << 20}, "xml svg plist xsd xsl xslt rss atom xhtml kml gpx resx csproj vcxproj props targets drawio")
	register(kind{family: table, commas: ",;\t|", most: 2 << 20}, "csv")
	register(kind{family: table, commas: "\t", most: 2 << 20}, "tsv tab")
	register(kind{family: records, most: 2 << 20}, "jsonl ndjson")
	manifest := *register(kind{family: data, format: "json", parse: parseJSON, cost: 30, names: noNames, most: 2 << 20}, "json jsonld geojson topojson webmanifest canvas code-workspace avsc ipynb")
	// Scripts can call one another, also as hooks, and run the files that the others name.
	manifest.names = pinNames
	manifest.whole = []string{`"scripts"`, `"main"`, `"module"`, `"types"`, `"typings"`, `"bin"`, `"exports"`, `"imports"`, `"files"`}
	byName["package.json"] = &manifest
	register(kind{family: data, format: "yaml", parse: parseYAML, cost: 130, names: pinNames, most: 256 << 10}, "yaml yml")
	register(kind{family: data, format: "toml", parse: parseTOML, cost: 130, names: pinNames, most: 512 << 10}, "toml")
}
