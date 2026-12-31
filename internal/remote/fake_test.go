package remote

import (
	"cmp"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testKey    = "sb_secret_do-not-show-this"
	testSecret = "do-not-show-this-either"
	pageSize   = 100
)

type fakeObject struct {
	data []byte
	id   string
	made time.Time
}

// fake is a bucket behind one of the two protocols.
type fake struct {
	mu      sync.Mutex
	objects map[string]fakeObject
	made    int // how many objects there ever were
	private bool
	none    bool // there is no bucket
	atomic  bool // only for S3

	asked int // requests
	// trouble may answer instead of the bucket.
	trouble func(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool
}

func md5Of(data []byte) string { return fmt.Sprintf("%x", md5.Sum(data)) }

func newFake() *fake { return &fake{objects: map[string]fakeObject{}, private: true, atomic: true} }

func (f *fake) start(t testing.TB, serve http.HandlerFunc) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.asked++
		trouble := f.trouble
		f.mu.Unlock()
		if trouble == nil || !trouble(w, r, serve) {
			serve(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (f *fake) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

func (f *fake) put(name, id string, data []byte) fakeObject {
	f.made++
	o := fakeObject{data, cmp.Or(f.objects[name].id, id, fmt.Sprint("id", f.made)), time.Now()}
	f.objects[name] = o
	return o
}

func (f *fake) after(prefix, after string) (names []string, more bool) {
	for name := range f.objects {
		if strings.HasPrefix(name, prefix) && name > after {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names[:min(len(names), pageSize)], len(names) > pageSize
}

func open(t testing.TB, c Config) Objects {
	t.Helper()
	o, err := Open(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func quick(o Objects) Objects {
	switch o := o.(type) {
	case *s3:
		o.pause = time.Millisecond
	case *supabase:
		o.pause = time.Millisecond
	}
	return o
}

func (f *fake) openS3(t testing.TB) Objects {
	return quick(open(t, Config{Address: "s3://b/a?endpoint=" + f.start(t, f.serveS3), AccessKey: "id", SecretKey: testSecret, Folder: "deep er"}))
}

func (f *fake) openSupabase(t testing.TB) Objects {
	return quick(open(t, Config{URL: f.start(t, f.serveSupabase), Key: testKey, Folder: "my folder"}))
}

func (f *fake) serveS3(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	no := func(status int, code string) {
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			fmt.Fprintf(w, "<Error><Code>%s</Code><Message>as asked with %s</Message></Error>", code, testSecret)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	name, ok := strings.CutPrefix(r.URL.Path, "/b/")
	if !ok || f.none {
		no(404, "NoSuchBucket")
		return
	} else if f.private && !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=id/") {
		no(403, "AccessDenied")
		return
	}
	o, there := f.objects[name]
	switch {
	case r.Method == http.MethodPut:
		if there && f.atomic && r.Header.Get("If-None-Match") == "*" {
			no(412, "PreconditionFailed")
			return
		}
		delete(f.objects, name)
		f.put(name, r.Header.Get(madeBy), data)
	case r.Method == http.MethodDelete:
		delete(f.objects, name)
		w.WriteHeader(204)
	case name == "":
		q := r.URL.Query()
		names, more := f.after(q.Get("prefix"), cmp.Or(q.Get("continuation-token"), q.Get("start-after")))
		var page struct {
			XMLName  xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
			Contents []struct {
				Key  string
				Size int
				ETag string
			}
			IsTruncated           bool
			NextContinuationToken string
		}
		for _, name := range names {
			page.Contents = append(page.Contents, struct {
				Key  string
				Size int
				ETag string
			}{name, len(f.objects[name].data), `"` + md5Of(f.objects[name].data) + `"`})
			page.NextContinuationToken = name
		}
		page.IsTruncated = more
		xml.NewEncoder(w).Encode(page)
	case !there:
		no(404, "NoSuchKey")
	default:
		w.Header().Set(madeBy, o.id)
		w.Header().Set("ETag", `"`+hash(o.data)+`"`)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(o.data)))
	}
}

func (f *fake) serveSupabase(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	no := func(status int, code, name, message string) {
		w.WriteHeader(max(400, status/500*status))
		json.NewEncoder(w).Encode(map[string]string{"statusCode": fmt.Sprint(status), "code": code, "error": name, "message": message})
	}
	noObject := func() { no(404, "NoSuchKey", "not_found", "Object not found") }
	taken := func() { no(409, "ResourceAlreadyExists", "Duplicate", "The resource already exists") }
	yes := func(v any) { json.NewEncoder(w).Encode(v) }
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("apikey") != testKey || r.Header.Get("Authorization") != "" {
		no(403, "AccessDenied", "Unauthorized", "Invalid Compact JWS "+r.Header.Get("apikey"))
		return
	}
	var ask struct {
		SourceKey, DestinationKey, Prefix, Cursor, ID string
		Public                                        *bool
	}
	if r.Header.Get("Content-Type") == "application/json" {
		json.Unmarshal(data, &ask)
	}
	path := strings.TrimPrefix(r.URL.Path, "/storage/v1/")
	info, isInfo := strings.CutPrefix(path, "object/info/authenticated/bonito/")
	get, isGet := strings.CutPrefix(path, "object/authenticated/bonito/")
	switch name := strings.TrimPrefix(path, "object/bonito/"); {
	case path == "bucket" && !f.none:
		taken()
	case path == "bucket":
		f.none, f.private = false, !*ask.Public && ask.ID == "bonito"
	case path == "object/list-v2/bonito":
		cursor, _ := base64.StdEncoding.DecodeString(ask.Cursor)
		names, more := f.after(ask.Prefix, strings.TrimPrefix(string(cursor), "l:"))
		page := map[string]any{"hasNext": more, "folders": []any{}}
		objects := []any{}
		for _, name := range names {
			o := f.objects[name]
			objects = append(objects, map[string]any{"name": name, "created_at": o.made, "metadata": map[string]any{"size": len(o.data), "eTag": `"` + md5Of(o.data) + `"`}})
			page["nextCursor"] = base64.StdEncoding.EncodeToString([]byte("l:" + name))
		}
		page["objects"] = objects
		yes(page)
	case f.none:
		no(404, "NoSuchBucket", "Bucket not found", "Bucket not found")
	case path == "bucket/bonito":
		yes(map[string]any{"id": "bonito", "public": !f.private})
	case path == "object/move":
		o, there := f.objects[ask.SourceKey]
		if _, full := f.objects[ask.DestinationKey]; !there {
			noObject()
		} else if full {
			taken()
		} else {
			delete(f.objects, ask.SourceKey)
			f.objects[ask.DestinationKey] = o
			yes(map[string]string{"message": "Successfully moved"})
		}
	case isInfo:
		if o, there := f.objects[info]; there {
			yes(map[string]any{"id": o.id, "size": len(o.data)})
		} else {
			noObject()
		}
	case isGet:
		o, there := f.objects[get]
		if !there {
			noObject()
			return
		}
		var from int
		if fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from); r.Header.Get("Range") != "" && from >= len(o.data) {
			no(500, "InternalError", "Internal", "Internal Server Error")
			return
		}
		w.Header().Set("ETag", `"`+hash(o.data)+`"`)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(o.data)))
	case r.Method == http.MethodPost && r.Header.Get("x-upsert") == "true":
		yes(map[string]string{"Id": f.put(name, "", data).id, "Key": "bonito/" + name})
	case r.Method == http.MethodDelete:
		if _, there := f.objects[name]; !there {
			noObject()
		} else {
			delete(f.objects, name)
			yes(map[string]string{"message": "Successfully deleted"})
		}
	default:
		no(400, "InvalidRequest", "Error", r.Method+" "+path)
	}
}
