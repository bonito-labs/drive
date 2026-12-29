// Notices collects the licenses of everything linked or embedded into bonito,
// writes them as one text file and an SPDX document, and fails on any license
// that is missing, unknown or not allowed.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// component is one thing someone else wrote that ships inside bonito.
type component struct {
	name, version, purl string
	licenses            []string
	files               []noticeFile
}

type noticeFile struct{ path, text string }

const releaseTargets = "darwin/amd64,darwin/arm64,linux/amd64,linux/arm64,windows/amd64"

// Files that look like licenses but cover nothing that is built in.
var notShipped = map[string]string{
	"modernc.org/memory/LICENSE-LOGO":    "covers the project's logo image",
	"std/crypto/internal/boring/LICENSE": "covers BoringSSL, built in only with GOEXPERIMENT=boringcrypto",
}

// Vendored files whose name does not say which library they belong to.
var partOf = map[string]string{"web/static/vendor/hooks.js": "preact"}

func main() {
	root := flag.String("root", ".", "repository `folder`")
	pkg := flag.String("pkg", "./cmd/bonito", "`package` that is shipped")
	targets := flag.String("targets", releaseTargets, "comma separated GOOS/GOARCH `list`")
	out := flag.String("out", "", "notices `file` to write")
	sbom := flag.String("sbom", "", "SPDX JSON `file` to write")
	version := flag.String("version", "", "release `version`, for -sbom")
	epoch := flag.Int64("epoch", 0, "release time in Unix `seconds`, for -sbom")
	sums := flag.String("sums", "", "SHA256SUMS `file` of the release archives, for -sbom")
	repository := flag.String("repository", "", "GitHub `owner/name` that holds the downloads, for -sbom")
	flag.Parse()

	err := func() error {
		components, err := collect(*root, *pkg, strings.Split(*targets, ","))
		if err != nil {
			return err
		}
		if *out != "" {
			if err := os.WriteFile(*out, render(components), 0o644); err != nil {
				return err
			}
		}
		if *sbom != "" {
			list, err := os.ReadFile(*sums)
			if err != nil {
				return err
			}
			doc, err := spdx(components, *version, time.Unix(*epoch, 0).UTC(), string(list), *repository)
			if err != nil {
				return err
			}
			data, err := json.MarshalIndent(doc, "", "  ")
			if err != nil {
				return err
			}
			return os.WriteFile(*sbom, append(data, '\n'), 0o644)
		}
		fmt.Fprintf(os.Stderr, "notices: %d components, all allowed\n", len(components))
		return nil
	}()
	if err != nil {
		fmt.Fprintf(os.Stderr, "notices:\n%v\n", err)
		os.Exit(1)
	}
}

type goPackage struct {
	ImportPath, Dir string
	Standard        bool
	Module          *struct {
		Path, Version, Dir string
		Main               bool
		Replace            *struct{ Version string }
	}
}

func collect(root, pkg string, targets []string) ([]component, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	env, err := goTool(root, nil, "env", "GOROOT", "GOVERSION")
	if err != nil {
		return nil, err
	}
	goroot, goversion, _ := strings.Cut(strings.TrimSpace(string(env)), "\n")

	packages := map[string]goPackage{}
	for _, target := range targets {
		goos, goarch, ok := strings.Cut(target, "/")
		if !ok {
			return nil, fmt.Errorf("%q is not GOOS/GOARCH", target)
		}
		data, err := goTool(root, []string{"GOOS=" + goos, "GOARCH=" + goarch, "CGO_ENABLED=0"},
			"list", "-deps", "-json=ImportPath,Dir,Standard,Module", pkg)
		if err != nil {
			return nil, err
		}
		for dec := json.NewDecoder(bytes.NewReader(data)); ; {
			var p goPackage
			if err := dec.Decode(&p); err == io.EOF {
				break
			} else if err != nil {
				return nil, err
			}
			packages[p.ImportPath] = p
		}
	}

	var problems []error
	std := &module{key: "std", name: "Go standard library", dirs: map[string]bool{}}
	std.version = strings.TrimPrefix(strings.TrimSpace(goversion), "go")
	std.root = filepath.Join(goroot, "src")
	modules := map[string]*module{}
	for _, p := range packages {
		m := std
		if !p.Standard {
			if p.Module == nil || p.Module.Main {
				continue
			}
			if m = modules[p.Module.Path]; m == nil {
				version := p.Module.Version
				if r := p.Module.Replace; r != nil && r.Version != "" {
					version = r.Version
				}
				m = &module{key: p.Module.Path, name: p.Module.Path, version: version, root: p.Module.Dir, dirs: map[string]bool{}}
				modules[p.Module.Path] = m
			}
		}
		// A license may sit beside a package or anywhere above it.
		for dir := p.Dir; dir != m.root && strings.HasPrefix(dir, m.root); dir = filepath.Dir(dir) {
			m.dirs[dir] = true
		}
		if !p.Standard {
			m.dirs[m.root] = true
		}
	}

	var components []component
	for _, m := range modules {
		c, err := m.component()
		c.purl = "pkg:golang/" + m.name + "@" + m.version
		components = append(components, c)
		problems = append(problems, err)
	}

	c, err := std.component()
	problems = append(problems, err)
	// Homebrew keeps Go's own license one folder above GOROOT.
	license := filepath.Join(goroot, "LICENSE")
	if _, err := os.Stat(license); err != nil {
		license = filepath.Join(goroot, "..", "LICENSE")
	}
	text, ids, err := readLicense(license, "Go's LICENSE", false)
	problems = append(problems, err)
	c.files = append([]noticeFile{{"LICENSE", text}}, slices.DeleteFunc(c.files, func(f noticeFile) bool { return f.text == text })...)
	c.licenses = union(c.licenses, ids)
	c.purl = "pkg:golang/stdlib@" + std.version
	components = append(components, c)

	vendored, err := webComponents(root)
	problems = append(problems, err)
	components = append(components, vendored...)

	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	slices.SortFunc(components, func(a, b component) int {
		return strings.Compare(a.name+"@"+a.version, b.name+"@"+b.version)
	})
	return components, nil
}

func goTool(dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}

var (
	licenseName = regexp.MustCompile(`(?i)(^|[-_.])(licen[sc]es?|copying|unlicense|notices?|copyright|ofl)([-_.]|$)`)
	sourceName  = regexp.MustCompile(`(?i)\.(go|c|h|s|js|mjs|ts|css)$`)
	thirdParty  = regexp.MustCompile(`(?i)3rd|third`)
	noticeName  = regexp.MustCompile(`(?i)notice`)
)

func isLicenseFile(e fs.DirEntry) bool {
	return !e.IsDir() && licenseName.MatchString(e.Name()) && !sourceName.MatchString(e.Name())
}

// readLicense reads one file and names the licenses in it, refusing those that
// may not ship.
func readLicense(file, label string, font bool) (string, []string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", label, err)
	}
	text := strings.TrimRight(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") + "\n"
	if name := refused(text); name != "" {
		return text, nil, fmt.Errorf("%s: %s is not allowed", label, name)
	}
	ids := classify(text)
	if !font && slices.Contains(ids, "OFL-1.1") {
		return text, nil, fmt.Errorf("%s: OFL-1.1 is allowed for fonts only", label)
	}
	return text, ids, nil
}

type module struct {
	key, name, version, root string
	dirs                     map[string]bool
}

func (m *module) component() (component, error) {
	c := component{name: m.name, version: m.version}
	var problems []error
	licensed := map[string]bool{}
	for dir := range m.dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		for _, e := range entries {
			if !isLicenseFile(e) {
				continue
			}
			rel, err := filepath.Rel(m.root, filepath.Join(dir, e.Name()))
			if err != nil {
				return c, err
			}
			rel = filepath.ToSlash(rel)
			if _, ok := notShipped[m.key+"/"+rel]; ok {
				continue
			}
			label := m.name + " " + rel
			text, ids, err := readLicense(filepath.Join(dir, e.Name()), label, false)
			c.files = append(c.files, noticeFile{rel, text})
			// A NOTICE file is passed on as it is. A list of third-party
			// licenses must be readable but does not name this module's own.
			third := thirdParty.MatchString(e.Name())
			switch {
			case err != nil:
				problems = append(problems, err)
			case noticeName.MatchString(e.Name()) && !third:
			case len(ids) == 0:
				problems = append(problems, fmt.Errorf("%s: unknown license", label))
			case !third:
				c.licenses = union(c.licenses, ids)
				licensed[dir] = true
			}
		}
	}
	// Go's own license covers the standard library and is added by the caller.
	if m.key != "std" && len(licensed) == 0 && len(problems) == 0 {
		problems = append(problems, fmt.Errorf("%s %s: no license file", m.name, m.version))
	}
	if m.key != "std" && len(licensed) > 0 && !licensed[m.root] {
		for dir := range m.dirs {
			if !coveredBy(licensed, dir, m.root) {
				problems = append(problems, fmt.Errorf("%s %s: no license file for %s", m.name, m.version, dir))
			}
		}
	}
	slices.SortFunc(c.files, func(a, b noticeFile) int { return strings.Compare(a.path, b.path) })
	c.files = slices.CompactFunc(c.files, func(a, b noticeFile) bool { return a.text == b.text })
	slices.SortFunc(problems, func(a, b error) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return c, errors.Join(problems...)
}

func coveredBy(licensed map[string]bool, dir, root string) bool {
	for ; strings.HasPrefix(dir, root); dir = filepath.Dir(dir) {
		if licensed[dir] {
			return true
		}
		if dir == root {
			break
		}
	}
	return false
}

func union(a, b []string) []string {
	a = append(a, b...)
	slices.Sort(a)
	return slices.Compact(a)
}

var (
	fontName = regexp.MustCompile(`(?i)\.(woff2?|ttf|otf|eot)$`)
	minified = regexp.MustCompile(`(?i)\.min\.(js|css)$`)
	section  = regexp.MustCompile(`(?m)^== (.+?)(?:-(\d[0-9A-Za-z.+]*))?\n`)
)

// webComponents finds the third-party files of the console: all of a vendor
// folder, and fonts and minified files anywhere. Each needs its license in the
// same folder. A license file there may hold several, under "== name-version".
func webComponents(root string) ([]component, error) {
	var components []component
	var problems []error
	web := filepath.Join(root, "web", "static")
	err := filepath.WalkDir(web, func(dir string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		vendor := slices.Contains(strings.Split(rel, "/"), "vendor")
		var files, licenses []string
		onlyFonts := true
		for _, e := range entries {
			switch name := e.Name(); {
			case e.IsDir() || strings.HasPrefix(name, "."):
			case isLicenseFile(e):
				licenses = append(licenses, name)
			case vendor || fontName.MatchString(name) || minified.MatchString(name):
				files = append(files, name)
				onlyFonts = onlyFonts && fontName.MatchString(name)
			}
		}
		if len(files) == 0 {
			return nil
		}
		if len(licenses) == 0 {
			problems = append(problems, fmt.Errorf("%s: no license file beside %s", rel, strings.Join(files, ", ")))
			return nil
		}
		whole := component{name: rel}
		var sections []component
		for _, name := range licenses {
			label := path.Join(rel, name)
			text, ids, err := readLicense(filepath.Join(dir, name), label, onlyFonts)
			if err != nil {
				problems = append(problems, err)
				continue
			}
			marks := section.FindAllStringSubmatchIndex(text, -1)
			if len(marks) == 0 {
				if len(ids) == 0 {
					problems = append(problems, fmt.Errorf("%s: unknown license", label))
				}
				whole.files = append(whole.files, noticeFile{label, text})
				whole.licenses = union(whole.licenses, ids)
				continue
			}
			// What stands before the first section is about all of them.
			preamble := strings.TrimSpace(text[:marks[0][0]])
			if preamble != "" {
				preamble += "\n\n"
			}
			for i, m := range marks {
				end := len(text)
				if i+1 < len(marks) {
					end = marks[i+1][0]
				}
				c := component{name: text[m[2]:m[3]]}
				if m[4] >= 0 {
					c.version = text[m[4]:m[5]]
				}
				body := strings.TrimRight(text[m[1]:end], "\n") + "\n"
				// An npm scope starts with @. Only the version separator is literal in a purl.
				c.purl = "pkg:npm/" + strings.ReplaceAll(c.name, "@", "%40") + "@" + c.version
				c.licenses = classify(body)
				c.files = []noticeFile{{label, preamble + body}}
				if len(c.licenses) == 0 {
					problems = append(problems, fmt.Errorf("%s %s: unknown license", label, c.name))
				}
				sections = append(sections, c)
			}
		}
		if len(whole.files) > 0 {
			components = append(components, whole)
		} else {
			for _, file := range files {
				want := partOf[rel+"/"+file]
				if want == "" {
					want = strings.TrimSuffix(strings.TrimSuffix(file, path.Ext(file)), ".min")
					if scope := path.Base(rel); strings.HasPrefix(scope, "@") {
						want = scope + "/" + want
					}
				}
				if !slices.ContainsFunc(sections, func(c component) bool { return c.name == want }) {
					problems = append(problems, fmt.Errorf("%s/%s: no license section for %q", rel, file, want))
				}
			}
		}
		components = append(components, sections...)
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return components, errors.Join(append(problems, err)...)
}

func render(components []component) []byte {
	var b bytes.Buffer
	b.WriteString("THIRD-PARTY NOTICES\n\nBonito Drive includes the work of others, listed here with its licenses.\n\n")
	title := func(c component) string {
		return strings.TrimSpace(c.name + " " + c.version)
	}
	for _, c := range components {
		fmt.Fprintf(&b, "  %s (%s)\n", title(c), strings.Join(c.licenses, ", "))
	}
	for _, c := range components {
		fmt.Fprintf(&b, "\n%s\n%s\nLicense: %s\n", strings.Repeat("=", 78), title(c), strings.Join(c.licenses, ", "))
		for _, f := range c.files {
			fmt.Fprintf(&b, "%s\n%s\n\n%s", strings.Repeat("-", 78), f.path, f.text)
		}
	}
	return b.Bytes()
}
