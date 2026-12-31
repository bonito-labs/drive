package cloud

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// storage speaks as much of Supabase Storage as Bonito uses, and has one bucket.
// With a real one behind it, it only passes the calls on, except while it is down.
type storage struct {
	url  string
	real http.Handler
	id   string // the access key ID, for S3

	mu      sync.Mutex
	key     string
	bucket  bool
	objects map[string]object
	made    int
	down    bool
	frozen  chan struct{} // no request is answered until it closes
	calls   map[string]int
	hook    func(what, name string) // before each request, without the lock
}

type object struct {
	id   string
	data []byte
	made time.Time
}

// newStorage is an imitation, unless the environment names real storage for tests:
// BONITO_TEST_SUPABASE_URL and BONITO_TEST_SUPABASE_KEY for a project without a
// bucket called bonito, or BONITO_TEST_BUCKET, as in s3://test?endpoint=URL, and
// its AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY.
func newStorage(t *testing.T) *storage {
	s := &storage{key: "sb_secret_of_a_test", objects: map[string]object{}, calls: map[string]int{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	s.url = srv.URL
	project, bucket := os.Getenv("BONITO_TEST_SUPABASE_URL"), os.Getenv("BONITO_TEST_BUCKET")
	if project != "" {
		s.supabase(t, project, os.Getenv("BONITO_TEST_SUPABASE_KEY"))
	} else if bucket != "" {
		s.bucketOf(t, bucket)
	}
	return s
}

func (s *storage) supabase(t *testing.T, project, key string) {
	to, err := url.Parse(project)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(method, path string) (int, string) {
		req, err := http.NewRequest(method, project+"/storage/v1/bucket/bonito"+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("apikey", key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	// Someone may live in it, and each test ends by removing the bucket.
	if status, body := ask("GET", ""); status == 200 || !strings.Contains(body, "Bucket not found") {
		t.Fatalf("the project for tests has to be reachable and have no bucket called bonito: %d %s", status, body)
	}
	t.Cleanup(func() {
		s.set(func() { s.down = true }) // a server that is still ending makes nothing new
		eventually(t, "the bucket is removed", func() bool {
			ask("POST", "/empty")
			ask("DELETE", "")
			_, body := ask("GET", "")
			return strings.Contains(body, "Bucket not found")
		})
	})
	s.real = &httputil.ReverseProxy{ErrorLog: quiet, ModifyResponse: s.note, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(to)
		r.Out.Header.Set("apikey", key)
	}}
}

// bucketOf gives each test a folder of its own, which stays in the bucket.
func (s *storage) bucketOf(t *testing.T, address string) {
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	to, err := url.Parse(q.Get("endpoint"))
	if err != nil || to.Host == "" {
		t.Fatal("BONITO_TEST_BUCKET needs an endpoint:", err)
	}
	q.Set("endpoint", s.url)
	u.Path, u.RawQuery = fmt.Sprintf("%s/%s-%d", u.Path, t.Name(), time.Now().UnixNano()), q.Encode()
	s.url, s.id, s.key = u.String(), os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY")
	// The host stays as it was signed.
	s.real = &httputil.ReverseProxy{ErrorLog: quiet, ModifyResponse: s.note, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(to)
		r.Out.Host = r.In.Host
	}}
}

var quiet = log.New(io.Discard, "", 0)

// typed is what a person enters when Bonito asks for the key.
func (s *storage) typed() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.id != "" {
		return s.id + "\n" + s.key + "\n"
	}
	return s.key + "\n"
}

func (s *storage) set(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

func (s *storage) names(prefix string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for name := range s.objects {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// pass gives a call to the real storage.
func (s *storage) pass(w http.ResponseWriter, r *http.Request) {
	_, path, _ := strings.Cut(r.URL.Path, "/blocks/")
	s.mu.Lock()
	hook, wrong := s.hook, s.id == "" && r.Header.Get("apikey") != s.key
	s.mu.Unlock()
	if hook != nil && path != "" {
		hook(r.Method, "blocks/"+path)
	}
	s.mu.Lock()
	down := s.down
	s.mu.Unlock()
	switch {
	case down:
		panic(http.ErrAbortHandler)
	case wrong:
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"Invalid API key"}`)
	default:
		s.real.ServeHTTP(w, r)
	}
}

// note keeps the names of the blocks that real storage took, for names.
func (s *storage) note(res *http.Response) error {
	r := res.Request
	if _, name, ok := strings.Cut(r.URL.Path, "/blocks/"); ok && res.StatusCode == 200 && (r.Method == "PUT" || r.Method == "POST") {
		s.set(func() { s.objects["blocks/"+name] = object{} })
	}
	return nil
}

func (s *storage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	frozen := s.frozen
	s.mu.Unlock()
	if frozen != nil {
		io.Copy(io.Discard, r.Body) // else nobody notices that the client left
		select {
		case <-frozen:
		case <-r.Context().Done():
		}
		panic(http.ErrAbortHandler)
	}
	if s.real != nil {
		s.pass(w, r)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	no := func(status int, code, name string) {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"statusCode": fmt.Sprint(status), "code": code, "error": name, "message": name})
	}
	missing := func() { no(404, "NoSuchKey", "not_found") }
	yes := func(v any) { json.NewEncoder(w).Encode(v) }

	var ask struct {
		SourceKey, DestinationKey, Prefix, Cursor string
	}
	if r.Header.Get("Content-Type") == "application/json" {
		json.Unmarshal(data, &ask)
	}
	path := strings.TrimPrefix(r.URL.Path, "/storage/v1/")
	what, name := r.Method, path
	for prefix, kind := range map[string]string{"object/info/authenticated/bonito/": "info", "object/authenticated/bonito/": "get", "object/list-v2/bonito": "list", "object/move": "move", "bucket": "bucket"} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			what, name = kind, rest
		}
	}
	switch what {
	case "move":
		name = ask.DestinationKey
	case "list":
		name = ask.Prefix
	default:
		name = strings.TrimPrefix(name, "object/bonito/")
	}
	s.mu.Lock()
	hook := s.hook
	s.mu.Unlock()
	if hook != nil {
		hook(what, name)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		panic(http.ErrAbortHandler) // as if the cable was out
	}
	if r.Header.Get("apikey") != s.key {
		no(403, "AccessDenied", "Unauthorized")
		return
	}
	s.calls[what]++
	if !s.bucket && what != "bucket" {
		no(404, "NoSuchBucket", "Bucket not found")
		return
	}
	o, there := s.objects[name]
	switch what {
	case "bucket":
		switch {
		case r.Method == http.MethodPost && s.bucket:
			no(409, "ResourceAlreadyExists", "Duplicate")
		case r.Method == http.MethodPost:
			s.bucket = true
			yes(map[string]string{"name": "bonito"})
		case !s.bucket:
			no(404, "NoSuchBucket", "Bucket not found")
		default:
			yes(map[string]any{"id": "bonito", "public": false})
		}
	case "list":
		cursor, _ := base64.StdEncoding.DecodeString(ask.Cursor)
		after := strings.TrimPrefix(string(cursor), "l:")
		var names []string
		for name := range s.objects {
			if strings.HasPrefix(name, ask.Prefix) && name > after {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		page := map[string]any{"hasNext": len(names) > 100, "folders": []any{}}
		objects := []any{}
		for _, name := range names[:min(100, len(names))] {
			objects = append(objects, map[string]any{"name": name, "created_at": s.objects[name].made, "metadata": map[string]any{"size": len(s.objects[name].data)}})
			page["nextCursor"] = base64.StdEncoding.EncodeToString([]byte("l:" + name))
		}
		page["objects"] = objects
		yes(page)
	case "move":
		from, ok := s.objects[ask.SourceKey]
		if !ok {
			missing()
		} else if there {
			no(409, "ResourceAlreadyExists", "Duplicate")
		} else {
			delete(s.objects, ask.SourceKey)
			s.objects[name] = from
			yes(map[string]string{"message": "Successfully moved"})
		}
	case "info":
		if !there {
			missing()
			return
		}
		yes(map[string]any{"id": o.id, "size": len(o.data)})
	case "get":
		if !there {
			missing()
			return
		}
		w.Header().Set("ETag", `"`+o.id+`"`)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(o.data)))
	case http.MethodPost:
		if !there {
			s.made++
			o.id = fmt.Sprint("id", s.made)
		}
		s.objects[name] = object{o.id, data, time.Now()}
		yes(map[string]string{"Id": o.id})
	case http.MethodDelete:
		if !there {
			missing()
			return
		}
		delete(s.objects, name)
		yes(map[string]string{"message": "Successfully deleted"})
	default:
		no(400, "InvalidRequest", r.Method+" "+path)
	}
}
