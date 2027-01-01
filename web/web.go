// Package web serves the browser console and the headers that keep drive
// contents from running in its origin.
package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

//go:embed all:static
var static embed.FS

const appPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob: data:; media-src 'self' blob:; " +
	"font-src 'self'; connect-src 'self'; frame-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'; " +
	"require-trusted-types-for 'script'; trusted-types 'none'"

var assetTypes = map[string]string{
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".txt":   "text/plain; charset=utf-8",
	".html":  "text/html; charset=utf-8",
}

// Handler serves the embedded console, its assets and the standalone demo.
func Handler() http.Handler {
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	return newConsole(files)
}

func newConsole(files fs.FS) *console {
	sum := sha256.New()
	err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, name)
		fmt.Fprintf(sum, "%q %d\n", name, len(data))
		sum.Write(data)
		return err
	})
	if err != nil {
		panic(err)
	}
	return &console{files: files, cache: &sync.Map{}, build: buildPrefix + hex.EncodeToString(sum.Sum(nil)[:16])}
}

// HandlerFS is Handler over other files, read again for every request, so that
// an edit shows on reload.
func HandlerFS(files fs.FS) http.Handler { return &console{files: files} }

const buildPrefix = "v-"

type console struct {
	files fs.FS
	cache *sync.Map // name to *asset; nil to read every time
	// build is a folder in the addresses index.html asks for. Scripts and styles
	// must name each other by relative paths, which stay inside it.
	build string
}

type asset struct {
	data []byte
	tag  string
	once sync.Once
	gz   []byte
}

func (a *asset) compressed() []byte {
	a.once.Do(func() {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		w.Write(a.data)
		w.Close()
		a.gz = b.Bytes()
	})
	return a.gz
}

func (c *console) load(name string) (*asset, bool) {
	if c.cache != nil {
		if a, ok := c.cache.Load(name); ok {
			return a.(*asset), true
		}
	}
	data, err := fs.ReadFile(c.files, name)
	if err != nil {
		return nil, false
	}
	if c.build != "" && name == "index.html" {
		data = bytes.ReplaceAll(data, []byte(`"/assets/`), []byte(`"/assets/`+c.build+"/"))
	}
	sum := sha256.Sum256(data)
	a := &asset{data: data, tag: hex.EncodeToString(sum[:16])}
	if c.cache != nil {
		kept, _ := c.cache.LoadOrStore(name, a)
		a = kept.(*asset)
	}
	return a, true
}

func (c *console) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", appPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	candidates := []string{"index.html"}
	keep := "no-cache"
	if name, ok := strings.CutPrefix(r.URL.Path, "/assets/"); ok {
		// A page of another build still gets this build's files, but must not keep them.
		if build, rest, ok := strings.Cut(name, "/"); ok && strings.HasPrefix(build, buildPrefix) {
			name = rest
			if build == c.build {
				keep = "public, max-age=31536000, immutable"
			}
		}
		candidates = []string{name}
	} else if r.URL.Path == "/demo" {
		http.Redirect(w, r, "/demo/", http.StatusTemporaryRedirect)
		return
	} else if strings.HasPrefix(r.URL.Path, "/demo/") {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "demo/" {
			name += "index.html"
		}
		candidates = []string{name}
	} else if r.URL.Path == "/favicon.ico" {
		candidates = []string{"favicon.ico", "favicon.svg"}
	}
	for _, name := range candidates {
		if a, ok := c.load(name); ok {
			serve(w, r, name, a, keep)
			return
		}
	}
	http.NotFound(w, r)
}

func serve(w http.ResponseWriter, r *http.Request, name string, a *asset, keep string) {
	h := w.Header()
	kind, ok := assetTypes[path.Ext(name)]
	if !ok {
		kind = "application/octet-stream"
	}
	body, tag := a.data, a.tag
	if strings.HasPrefix(kind, "text/") || kind == "image/svg+xml" {
		h.Set("Vary", "Accept-Encoding")
		if AcceptsGzip(r.Header.Get("Accept-Encoding")) {
			h.Set("Content-Encoding", "gzip")
			body, tag = a.compressed(), tag+"-gz"
		}
	}
	tag = `"` + tag + `"`
	h.Set("ETag", tag)
	h.Set("Cache-Control", keep)
	for match := range strings.SplitSeq(r.Header.Get("If-None-Match"), ",") {
		if match = strings.TrimPrefix(strings.TrimSpace(match), "W/"); match == tag || match == "*" {
			h.Del("Content-Encoding")
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	h.Set("Content-Type", kind)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodGet {
		w.Write(body)
	}
}

// AcceptsGzip reads an Accept-Encoding header.
func AcceptsGzip(header string) bool {
	for part := range strings.SplitSeq(header, ",") {
		coding, params, _ := strings.Cut(part, ";")
		if strings.EqualFold(strings.TrimSpace(coding), "gzip") {
			q, found := strings.CutPrefix(strings.TrimSpace(params), "q=")
			weight, err := strconv.ParseFloat(q, 64)
			return !found || err != nil || weight > 0
		}
	}
	return false
}

// Policies for drive files. Whatever a browser could run as a page is
// sandboxed, which gives it no scripts and an origin of its own.
const (
	pagePolicy  = "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; frame-ancestors 'self'"
	textPolicy  = "sandbox; default-src 'none'; frame-ancestors 'self'"
	mediaPolicy = "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'self'"
	pdfPolicy   = "default-src 'none'; object-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'self'"
)

type fileType struct{ kind, policy string }

var fileTypes = func() map[string]fileType {
	types := map[string]fileType{
		"html": {"text/html; charset=utf-8", pagePolicy}, "htm": {"text/html; charset=utf-8", pagePolicy},
		"xhtml": {"application/xhtml+xml; charset=utf-8", pagePolicy}, "svg": {"image/svg+xml", pagePolicy},
		"xml": {"application/xml; charset=utf-8", pagePolicy}, "pdf": {"application/pdf", pdfPolicy},
	}
	for ext, kind := range map[string]string{
		"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg", "gif": "image/gif", "webp": "image/webp",
		"avif": "image/avif", "bmp": "image/bmp", "ico": "image/x-icon",
		"mp3": "audio/mpeg", "wav": "audio/wav", "ogg": "audio/ogg", "oga": "audio/ogg", "m4a": "audio/mp4",
		"aac": "audio/aac", "flac": "audio/flac", "opus": "audio/ogg",
		"mp4": "video/mp4", "m4v": "video/mp4", "webm": "video/webm", "ogv": "video/ogg", "mov": "video/quicktime",
	} {
		types[ext] = fileType{kind, mediaPolicy}
	}
	// A name without a dot is its own extension here, which covers Makefile and the like.
	for _, ext := range strings.Fields(`txt text md markdown log csv tsv json jsonl yaml yml toml ini cfg conf
		go mod sum py rb php pl lua r js mjs cjs ts tsx jsx vue svelte css scss less c h cc cpp hpp cs m
		rs java kt scala swift dart sh bash zsh fish ps1 sql proto graphql tf hcl nix diff patch tex bib srt vtt
		lock env example gitignore gitattributes editorconfig dockerfile makefile readme license`) {
		types[ext] = fileType{"text/plain; charset=utf-8", textPolicy}
	}
	return types
}()

// Office documents are searchable but have no browser preview.
var attachmentTypes = map[string]string{
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".docm": "application/vnd.ms-word.document.macroEnabled.12",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".pptm": "application/vnd.ms-powerpoint.presentation.macroEnabled.12",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".xlsm": "application/vnd.ms-excel.sheet.macroEnabled.12",
}

// FileHeaders sets the headers for sending a drive file, whose contents are
// hostile, from the same origin as the session. download asks the browser to
// save the file instead of showing it.
func FileHeaders(h http.Header, name string, download bool) {
	name = strings.ToValidUTF8(name, "�")
	name = name[strings.LastIndexByte(name, '/')+1:]
	if name == "" {
		name = "file"
	}
	t, preview := fileTypes[strings.ToLower(name[strings.LastIndexByte(name, '.')+1:])]
	if !preview {
		t = fileType{attachmentTypes[strings.ToLower(path.Ext(name))], textPolicy}
		if t.kind == "" {
			t.kind = "application/octet-stream"
		}
	}
	disposition := "inline"
	if download || !preview {
		disposition = "attachment"
	}
	h.Set("Content-Type", t.kind)
	h.Set("Content-Security-Policy", t.policy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Disposition", disposition+`; filename="`+asciiName(name)+`"; filename*=UTF-8''`+encodeName(name))
}

// asciiName is the fallback for clients that ignore filename*.
func asciiName(name string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r >= utf8.RuneSelf || r == 0x7f || r == '"' || r == '\\' || r == '%' {
			return '_'
		}
		return r
	}, name)
}

// encodeName percent-encodes every byte that is not an attr-char of RFC 5987.
func encodeName(name string) string {
	var b strings.Builder
	for _, c := range []byte(name) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte("0123456789ABCDEF"[c>>4])
			b.WriteByte("0123456789ABCDEF"[c&15])
		}
	}
	return b.String()
}
