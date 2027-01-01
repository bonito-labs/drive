package web

import (
	"compress/gzip"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

var sample = fstest.MapFS{
	"index.html":       {Data: []byte("<!doctype html><title>app</title>")},
	"app.js":           {Data: []byte(strings.Repeat("export const a = 1;\n", 100))},
	"fonts/next.woff2": {Data: []byte("font")},
	"favicon.svg":      {Data: []byte("<svg/>")},
}

func get(h http.Handler, method, target string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://x/", nil)
	r.URL.Path = target
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHeadersOnEveryAnswer(t *testing.T) {
	h := HandlerFS(sample)
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/", 200}, {"HEAD", "/assets/app.js", 200}, {"GET", "/assets/none", 404}, {"POST", "/", 405},
	} {
		w := get(h, c.method, c.path)
		if w.Code != c.status {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, w.Code, c.status)
		}
		for name, value := range map[string]string{
			"Content-Security-Policy": appPolicy, "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer",
			"Cross-Origin-Opener-Policy": "same-origin", "Permissions-Policy": "camera=(), microphone=(), geolocation=()",
		} {
			if got := w.Header().Get(name); got != value {
				t.Errorf("%s %s: %s = %q", c.method, c.path, name, got)
			}
		}
	}
	for _, part := range []string{"default-src 'none'", "script-src 'self';", "frame-ancestors 'none'", "trusted-types 'none'"} {
		if !strings.Contains(appPolicy, part) {
			t.Errorf("policy lacks %s", part)
		}
	}
}

func TestAssetsAndFallthrough(t *testing.T) {
	h := HandlerFS(sample)
	for p, kind := range map[string]string{
		"/assets/app.js": "text/javascript; charset=utf-8", "/assets/fonts/next.woff2": "font/woff2",
		"/favicon.ico": "image/svg+xml",
	} {
		if w := get(h, "GET", p); w.Code != 200 || w.Header().Get("Content-Type") != kind || w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s = %d %v", p, w.Code, w.Header())
		}
	}
	for _, p := range []string{"/", "/d/Notes/a%20b", "//evil.example/x", "/a/../../etc/passwd", "/x\x00y", "/assets", "/<script>"} {
		if w := get(h, "GET", p); w.Code != 200 || w.Body.String() != string(sample["index.html"].Data) {
			t.Errorf("%q = %d %q", p, w.Code, w.Body)
		}
	}
	for _, p := range []string{"/assets/", "/assets/fonts", "/assets/../web.go", "/assets//app.js", "/assets/missing.js"} {
		if w := get(h, "GET", p); w.Code != 404 {
			t.Errorf("%q = %d", p, w.Code)
		}
	}
	if w := get(HandlerFS(fstest.MapFS{}), "GET", "/favicon.ico"); w.Code != 404 {
		t.Errorf("favicon without a file = %d", w.Code)
	}
	if w := get(h, "HEAD", "/assets/app.js"); w.Body.Len() != 0 || w.Header().Get("Content-Length") != "2000" {
		t.Errorf("HEAD sent %d bytes, length %s", w.Body.Len(), w.Header().Get("Content-Length"))
	}
	if w := get(Handler(), "GET", "/anything"); w.Code != 200 || w.Body.Len() == 0 {
		t.Errorf("embedded index = %d", w.Code)
	}
}

func TestStandaloneDemo(t *testing.T) {
	h := Handler()
	if w := get(h, "GET", "/demo"); w.Code != 307 || w.Header().Get("Location") != "/demo/" {
		t.Fatalf("demo redirect = %d %v", w.Code, w.Header())
	}
	for address, kind := range map[string]string{
		"/demo/": "text/html", "/demo/demo.js": "text/javascript", "/demo/demo.css": "text/css",
	} {
		w := get(h, "GET", address)
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), kind) ||
			w.Header().Get("Content-Security-Policy") != appPolicy || w.Body.Len() == 0 {
			t.Errorf("%s = %d %v", address, w.Code, w.Header())
		}
	}
	if w := get(h, "GET", "/demo/missing.js"); w.Code != 404 {
		t.Errorf("missing demo asset = %d", w.Code)
	}
}

func TestEtagAndGzip(t *testing.T) {
	h := HandlerFS(sample)
	plain := get(h, "GET", "/assets/app.js")
	packed := get(h, "GET", "/assets/app.js", "Accept-Encoding", "br, gzip")
	if packed.Header().Get("Content-Encoding") != "gzip" || packed.Header().Get("Vary") != "Accept-Encoding" || packed.Body.Len() >= plain.Body.Len() {
		t.Fatalf("not compressed: %v", packed.Header())
	}
	zr, err := gzip.NewReader(packed.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(zr); err != nil || string(got) != plain.Body.String() {
		t.Fatalf("gzip changed the content: %v", err)
	}
	a, b := plain.Header().Get("ETag"), packed.Header().Get("ETag")
	if a == "" || a == b || strings.HasPrefix(a, "W/") {
		t.Fatalf("etags %q and %q", a, b)
	}
	if w := get(h, "GET", "/assets/app.js", "If-None-Match", `"other", `+a); w.Code != 304 || w.Body.Len() != 0 {
		t.Errorf("revalidation = %d", w.Code)
	}
	if w := get(h, "GET", "/assets/app.js", "If-None-Match", `"other"`); w.Code != 200 {
		t.Errorf("another etag = %d", w.Code)
	}
	if w := get(h, "GET", "/assets/app.js", "Accept-Encoding", "gzip;q=0"); w.Header().Get("Content-Encoding") != "" {
		t.Error("gzip sent although refused")
	}
	if w := get(h, "GET", "/assets/fonts/next.woff2", "Accept-Encoding", "gzip"); w.Header().Get("Content-Encoding") != "" {
		t.Error("a font was compressed")
	}
}

// askedFor follows every address the page reaches: from index.html, from
// scripts to the modules they import, and from styles to their fonts.
func askedFor(t *testing.T, h http.Handler) map[string]*httptest.ResponseRecorder {
	t.Helper()
	found := map[string]*httptest.ResponseRecorder{}
	var follow func(from *url.URL, address string)
	follow = func(from *url.URL, address string) {
		to, err := from.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if to.Scheme == "data" || found[to.Path] != nil {
			return
		}
		w := get(h, "GET", to.Path)
		found[to.Path] = w
		if w.Code != 200 {
			t.Errorf("%s, from %s = %d", to.Path, from.Path, w.Code)
		}
		rule := map[string]*regexp.Regexp{".html": attributes, "": attributes, ".js": imports, ".css": styleURLs}[path.Ext(to.Path)]
		if rule != nil {
			for _, m := range rule.FindAllStringSubmatch(w.Body.String(), -1) {
				if path.Ext(to.Path) != ".js" || strings.HasPrefix(m[1], ".") || strings.HasPrefix(m[1], "/") {
					follow(to, m[1])
				}
			}
		}
	}
	follow(&url.URL{Scheme: "http", Host: "x", Path: "/"}, "/")
	return found
}

var (
	attributes = regexp.MustCompile(`(?:href|src)="([^"]+)"`)
	styleURLs  = regexp.MustCompile(`(?:url\(|@import\s+)["']?([^"')]+)`)
)

func TestReloadAsksOnlyForThePage(t *testing.T) {
	files, err := fs.Sub(static, "static")
	if err != nil {
		t.Fatal(err)
	}
	plain := HandlerFS(files)
	reached := askedFor(t, Handler())
	var again []string
	kinds := map[string]int{}
	for address, w := range reached {
		if !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
			again = append(again, address)
			continue
		}
		kinds[path.Ext(address)]++
		_, name, _ := strings.Cut(strings.TrimPrefix(address, "/assets/"), "/")
		if old := get(plain, "GET", "/assets/"+name); old.Code != 200 || w.Body.String() != old.Body.String() || w.Header().Get("ETag") != old.Header().Get("ETag") {
			t.Errorf("%s differs from /assets/%s", address, name)
		}
	}
	if len(again) != 1 || again[0] != "/" {
		t.Errorf("a reload asks again for %d of %d addresses: %q", len(again), len(reached), again)
	}
	if kinds[".js"] < 70 || kinds[".css"] < 5 || kinds[".woff2"] < 2 || kinds[".svg"] < 1 {
		t.Errorf("followed too little: %v", kinds)
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), buildPrefix) {
			t.Errorf("%s looks like a build", e.Name())
		}
	}
}

func TestBuildsDoNotMix(t *testing.T) {
	site := func(app string) *console {
		return newConsole(fstest.MapFS{
			"index.html": {Data: []byte(`<script src="/assets/app.js"></script>`)},
			"app.js":     {Data: []byte(app)},
			"same.js":    {Data: []byte("same")},
		})
	}
	first, second := site("one"), site("two")
	if first.build == second.build || first.build != site("one").build {
		t.Fatalf("builds %s and %s", first.build, second.build)
	}
	const revalidate, forever = "no-cache", "public, max-age=31536000, immutable"
	check := func(h http.Handler, address, etag, body, keep string, status int) string {
		t.Helper()
		w := get(h, "GET", address, "If-None-Match", etag)
		if w.Code != status || status == 200 && w.Body.String() != body || w.Header().Get("Cache-Control") != keep {
			t.Errorf("%s = %d %q, %q", address, w.Code, w.Body, w.Header().Get("Cache-Control"))
		}
		return w.Header().Get("ETag")
	}
	page := func(c *console) string { return `<script src="/assets/` + c.build + `/app.js"></script>` }

	// The page itself changes with any file, so its old copy is never confirmed.
	old := check(first, "/", "", page(first), revalidate, 200)
	check(first, "/", old, "", revalidate, 304)
	check(second, "/", old, page(second), revalidate, 200)

	// A tab of the first build asks the second, and later the first again.
	app := "/assets/" + first.build + "/app.js"
	one := check(first, app, "", "one", forever, 200)
	check(first, app, one, "", forever, 304)
	two := check(second, app, one, "two", revalidate, 200)
	check(second, app, two, "", revalidate, 304)
	check(first, app, two, "one", forever, 200)
	same := "/assets/" + first.build + "/same.js"
	check(first, same, check(second, same, "", "same", revalidate, 200), "", forever, 304)

	check(first, "/assets/app.js", "", "one", revalidate, 200)
	check(first, "/assets/"+buildPrefix+"/app.js", "", "one", revalidate, 200)
	for _, missing := range []string{"/none.js", "/", "", "/" + first.build + "/app.js"} {
		check(first, "/assets/"+first.build+missing, "", "", "", 404)
	}

	edited := HandlerFS(first.files)
	check(edited, "/", "", `<script src="/assets/app.js"></script>`, revalidate, 200)
	check(edited, app, "", "one", revalidate, 200)
}

func TestFileHeaders(t *testing.T) {
	const page, text, media, pdf = pagePolicy, textPolicy, mediaPolicy, pdfPolicy
	for _, c := range []struct{ name, kind, policy, disposition string }{
		{"a.PNG", "image/png", media, "inline"},
		{"a.jpeg", "image/jpeg", media, "inline"},
		{"a.wav", "audio/wav", media, "inline"},
		{"a.mp4", "video/mp4", media, "inline"},
		{"a.pdf", "application/pdf", pdf, "inline"},
		{"Draft 1.DOCX", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", text, "attachment"},
		{"a.docm", "application/vnd.ms-word.document.macroEnabled.12", text, "attachment"},
		{"a.pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation", text, "attachment"},
		{"a.pptm", "application/vnd.ms-powerpoint.presentation.macroEnabled.12", text, "attachment"},
		{"a.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", text, "attachment"},
		{"a.xlsm", "application/vnd.ms-excel.sheet.macroEnabled.12", text, "attachment"},
		{"docx", "application/octet-stream", text, "attachment"},
		{"a.xlsx.bak", "application/octet-stream", text, "attachment"},
		{"a.html", "text/html; charset=utf-8", page, "inline"},
		{"a.HTM", "text/html; charset=utf-8", page, "inline"},
		{"a.xhtml", "application/xhtml+xml; charset=utf-8", page, "inline"},
		{"a.svg", "image/svg+xml", page, "inline"},
		{"a.xml", "application/xml; charset=utf-8", page, "inline"},
		{"a.js", "text/plain; charset=utf-8", text, "inline"},
		{"a.md", "text/plain; charset=utf-8", text, "inline"},
		{"data.csv", "text/plain; charset=utf-8", text, "inline"},
		{"Makefile", "text/plain; charset=utf-8", text, "inline"},
		{"a.bin", "application/octet-stream", text, "attachment"},
		{"a.html ", "application/octet-stream", text, "attachment"},
		{"noext", "application/octet-stream", text, "attachment"},
		{"", "application/octet-stream", text, "attachment"},
	} {
		h := http.Header{}
		FileHeaders(h, c.name, false)
		disposition, _, _ := strings.Cut(h.Get("Content-Disposition"), ";")
		if h.Get("Content-Type") != c.kind || h.Get("Content-Security-Policy") != c.policy || disposition != c.disposition {
			t.Errorf("%q: %v", c.name, h)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cross-Origin-Resource-Policy") != "same-origin" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%q: %v", c.name, h)
		}
		FileHeaders(h, c.name, true)
		if h.Get("Content-Type") != c.kind || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment;") {
			t.Errorf("%q: download headers: %v", c.name, h)
		}
	}
	for ext, ft := range fileTypes {
		scriptable := strings.Contains(ft.kind, "html") || strings.Contains(ft.kind, "xml")
		if scriptable && !strings.HasPrefix(ft.policy, "sandbox;") || strings.Contains(ft.kind, "javascript") {
			t.Errorf(".%s can run: %+v", ext, ft)
		}
	}
	if strings.Contains(pdfPolicy, "sandbox") || strings.Contains(pagePolicy+textPolicy, "allow-") {
		t.Error("wrong sandbox")
	}
}

func TestFileHeadersHostileNames(t *testing.T) {
	for _, name := range []string{
		`say "hi".txt`, `back\slash.txt`, "a\r\nSet-Cookie: x=1.txt", "tab\there.html", "报告 مرحبا 🎉.pdf",
		"%20 # ? ; =.md", "<img src=x onerror=alert(1)>.txt", "bad\xffutf8.txt", strings.Repeat("n", 200) + ".svg", "'; filename=x.html",
	} {
		h := http.Header{}
		FileHeaders(h, name, false)
		value := h.Get("Content-Disposition")
		if strings.ContainsFunc(value, func(r rune) bool { return r < ' ' || r > '~' }) {
			t.Errorf("%q leaks bytes: %q", name, value)
		}
		if strings.Count(value, `"`) != 2 || strings.Contains(value, `\`) {
			t.Errorf("%q breaks the quoting: %q", name, value)
		}
		_, params, err := mime.ParseMediaType(value)
		if err != nil || params["filename"] != strings.ToValidUTF8(name, "�") {
			t.Errorf("%q reads back as %q, %v", name, params["filename"], err)
		}
	}
}

// allowedURLs may appear in our own files: XML namespaces and links to follow, not requests.
var allowedURLs = []string{
	"http://www.w3.org/",
	"https://github.com/bonito-labs/drive",
	"https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_access-keys.html",
	"https://supabase.com/dashboard/project/_/storage/s3",
}

var (
	htmlRules = map[string]*regexp.Regexp{
		"inline script":   regexp.MustCompile(`(?i)<script(?:\s[^>]*)?>\s*[^\s<]`),
		"script, no src":  regexp.MustCompile(`(?i)<script(?:\s+(?:type|defer|async|nomodule|crossorigin)(?:=(?:"[^"]*"|'[^']*'|[^\s>]+))?)*\s*>`),
		"style element":   regexp.MustCompile(`(?i)<style\b`),
		"style attribute": regexp.MustCompile(`(?i)<[^>]*[\s"'/]style\s*=`),
		"event attribute": regexp.MustCompile(`(?i)<[^>]*[\s"'/]on[a-z]+\s*=`),
	}
	scriptRules = map[string]*regexp.Regexp{
		"HTML sink":  regexp.MustCompile(`\.(?:innerHTML|outerHTML)\b|\b(?:innerHTML|outerHTML|dangerouslySetInnerHTML)\s*[:=]|["'](?:innerHTML|outerHTML)["']|\binsertAdjacentHTML\b`),
		"code sink":  regexp.MustCompile(`\bdocument\s*\.\s*write(?:ln)?\b|\beval\s*\(`),
		"HTML parse": regexp.MustCompile(`\bcreateContextualFragment\b`),
	}
	remoteURL = regexp.MustCompile(`(?i)\bhttps?://[a-z0-9\[][^\s"'<>)` + "`" + `]*`)
	imports   = regexp.MustCompile(`(?m)(?:^\s*(?:import|export)\b[^;'"]*?\bfrom\s*|^\s*import\s*|\bimport\s*\(\s*)["']([^"']+)["']`)
)

func checkStatic(files fs.FS) (problems []string, err error) {
	err = fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(name, "vendor/") || strings.HasPrefix(name, "fonts/") {
			return err
		}
		ext := path.Ext(name)
		if ext != ".js" && ext != ".css" && ext != ".html" {
			return nil
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		text := string(data)
		report := func(what string) { problems = append(problems, name+": "+what) }
		for _, url := range remoteURL.FindAllString(text, -1) {
			allowed := false
			for _, prefix := range allowedURLs {
				allowed = allowed || strings.HasPrefix(url, prefix)
			}
			if !allowed {
				report("remote URL " + url)
			}
		}
		rules := map[string]*regexp.Regexp{}
		switch ext {
		case ".html":
			rules = htmlRules
		case ".js":
			rules = scriptRules
			for _, m := range imports.FindAllStringSubmatch(text, -1) {
				target, absolute := strings.CutPrefix(m[1], "/assets/")
				if !absolute && strings.HasPrefix(m[1], ".") {
					target = path.Join(path.Dir(name), m[1])
				} else if !absolute {
					report("import a browser cannot resolve " + m[1])
					continue
				}
				if info, err := fs.Stat(files, target); err != nil || info.IsDir() {
					report("import of a missing file " + m[1])
				}
			}
		}
		for what, rule := range rules {
			if found := rule.FindString(text); found != "" {
				report(what + " " + found)
			}
		}
		return nil
	})
	return problems, err
}

func TestStaticFiles(t *testing.T) {
	files, err := fs.Sub(static, "static")
	if err != nil {
		t.Fatal(err)
	}
	problems, err := checkStatic(files)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

func TestStaticCheckFindsProblems(t *testing.T) {
	bad := map[string]string{
		"a.html": `<script>x()</script>`, "b.html": `<style>a{}</style>`, "c.html": `<p style="x">`,
		"d.html": `<img src=x onerror=a()>`, "e.css": `@import "https://fonts.example/x.css";`,
		"f.js": `import { a } from "./missing.js";`, "g.js": `el.innerHTML = x;`, "h.js": `eval (x)`,
		"i.js": "import {\n  a,\n} from \"preact\";", "j.js": `const m = await import("../gone.js");`,
		"k.js": `document.write(x)`, "l.js": `el.insertAdjacentHTML("x", y)`, "m.js": "html`<p innerHTML=${x}/>`",
		"n.js": `el["outerHTML"] = x`,
	}
	files := fstest.MapFS{
		"ok.html":      {Data: []byte(`<!doctype html><link rel=stylesheet href=/assets/a.css><script type="module" src="/assets/ok.js"></script>`)},
		"ok.js":        {Data: []byte("import \"./vendor/x.js\";\nconst ns = \"http://www.w3.org/2000/svg\";\nconst s = \"https://\";")},
		"vendor/x.js":  {Data: []byte(`el.innerHTML = "https://example.com"`)},
		"fonts/a.html": {Data: []byte(`<style>`)},
	}
	for name, text := range bad {
		files[name] = &fstest.MapFile{Data: []byte(text)}
	}
	problems, err := checkStatic(files)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, p := range problems {
		name, _, _ := strings.Cut(p, ":")
		found[name] = true
	}
	for name := range bad {
		if !found[name] {
			t.Errorf("%s passed: %q", name, bad[name])
		}
	}
	for name := range found {
		if _, ok := bad[name]; !ok {
			t.Errorf("%s should pass: %v", name, problems)
		}
	}
}
