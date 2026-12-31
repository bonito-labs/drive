package remote

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// supabase keeps objects in Supabase Storage, through its own REST API because
// that needs no more than the address of the project and one key.
type supabase struct {
	web
	bucket string
	prefix string // of every name, "" or ending in a slash
}

// SupabaseBucket is the bucket in a project that Bonito makes unless another is chosen.
const SupabaseBucket = "bonito"

// fresh is where Create uploads. List leaves it out unless it is asked for.
var fresh = Scratch[1]

func openSupabase(c Config) (*supabase, error) {
	u, err := url.Parse(strings.TrimSpace(c.URL))
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the project URL looks like https://abcdefghijklmnopqrst.supabase.co. Copy it from the settings of the project in the Supabase dashboard")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && u.Hostname() != "localhost" && !ip.IsLoopback() {
		return nil, errors.New("the project URL has to begin with https://, else others on the network could read the key")
	}
	key := strings.TrimSpace(c.Key)
	project, hosted := strings.CutSuffix(u.Hostname(), ".supabase.co")
	if !hosted {
		project = ""
	}
	if err := checkKey(key, project); err != nil {
		return nil, err
	}
	s := &supabase{web: newWeb(key), bucket: cmp.Or(c.Bucket, SupabaseBucket)}
	if strings.Contains(s.bucket, "/") || checkName(s.bucket) != nil {
		return nil, fmt.Errorf("%q cannot be the name of a bucket", s.bucket)
	}
	if s.prefix, err = folderPrefix(c.Folder); err != nil {
		return nil, err
	}
	s.base = url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/storage/v1/"}
	s.read = s.refusal
	s.auth = func(req *http.Request, _ []byte) {
		req.Header.Set("apikey", key)
		if !strings.HasPrefix(key, "sb_") { // the new keys are no tokens
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	return s, nil
}

const whereKey = "Use the secret key, from API Keys in the settings of the project in the Supabase dashboard. It begins with sb_secret_"

func checkKey(key, project string) error {
	switch {
	case key == "":
		return errors.New("the key is missing. " + whereKey)
	case strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }):
		return errors.New("the key has spaces or other characters in it that do not belong there. Copy it again")
	case strings.HasPrefix(key, "sb_secret_"):
		return nil
	case strings.HasPrefix(key, "sb_publishable_"):
		return errors.New("this is the publishable key, which may not store files. " + whereKey)
	}
	parts := strings.Split(key, ".")
	if len(parts) != 3 {
		return errors.New("this is not the secret key of a Supabase project. " + whereKey)
	}
	var claims struct{ Role, Ref string }
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil || json.Unmarshal(data, &claims) != nil {
		return errors.New("the key is damaged. Copy it again")
	} else if claims.Role != "service_role" {
		return fmt.Errorf("this is the %s key, which may not store files. %s", cmp.Or(claims.Role, "wrong"), whereKey)
	} else if claims.Ref != "" && project != "" && project != claims.Ref {
		return fmt.Errorf("the key belongs to the project %s and the URL to the project %s", claims.Ref, project)
	}
	return nil
}

func (s *supabase) refusal(res *http.Response, body []byte) *refusal {
	var problem struct {
		StatusCode           any
		Error, Message, Code string
	}
	json.Unmarshal(body, &problem)
	if problem.Error == "Bucket not found" {
		problem.Code = "NoSuchBucket" // older versions send no code
	}
	r := &refusal{status: res.StatusCode, code: problem.Code, text: said(res, problem.Error, problem.Message)}
	// The status in the body is the true one. That of the answer is mostly 400.
	if status, err := strconv.Atoi(fmt.Sprint(problem.StatusCode)); err == nil && status >= 300 && status < 600 {
		r.status = status
	}
	// An object that has just been replaced can be found and then have no content.
	half := problem.Message == "The resource was not found"
	r.missing = r.status == http.StatusNotFound && !half && (r.code == "NoSuchKey" || problem.Error == "not_found")
	r.taken = r.status == http.StatusConflict && problem.Error == "Duplicate"
	r.again = half || r.status >= 500 || r.status == http.StatusConflict && r.code == "TransactionError"
	why := ""
	switch r.status {
	case http.StatusTooManyRequests, http.StatusRequestTimeout, http.StatusLocked, 499:
		r.again = true
	case 540:
		r.again, r.down, r.kind = false, true, ErrPaused
		why = "this Supabase project is paused. Restore it in the Supabase dashboard, then try again"
	case http.StatusPaymentRequired:
		r.down = true
		why = "Supabase has restricted this project because of its plan or a bill. The Supabase dashboard tells more"
	case http.StatusUnauthorized, http.StatusForbidden:
		why = "Supabase refuses the key. " + whereKey
	case http.StatusRequestEntityTooLarge:
		why = "this Supabase project does not take files that large. Raise the upload limit in its storage settings"
	case http.StatusUnsupportedMediaType:
		why = fmt.Sprintf("the bucket %q only takes files of some types. Remove that restriction, or use another bucket", s.bucket)
	}
	switch {
	case r.status == http.StatusUnauthorized || r.status == http.StatusForbidden || cmp.Or(r.code, problem.Error) == "InvalidJWT":
		r.kind = ErrRefused
	case r.status == http.StatusPaymentRequired || r.code == "DatabaseReadOnly": // which Supabase makes it when it is full
		r.kind = ErrFull
	}
	if r.code == "NoSuchBucket" {
		why = fmt.Sprintf("the bucket %q is no longer there", s.bucket)
	}
	if why != "" {
		r.text = why + " (" + r.text + ")"
	}
	return r
}

// object is a request that no cache answers.
func (s *supabase) object(method, kind, name string) request {
	r := request{method: method, path: kind + s.bucket + "/" + s.prefix + name}
	if method == http.MethodGet {
		r.query = url.Values{"cacheNonce": {rand.Text()}}
	}
	return r
}

func (s *supabase) send(method, path string, body any) request {
	data, _ := json.Marshal(body)
	return request{method: method, path: path, body: data, header: map[string]string{"Content-Type": "application/json"}}
}

func into(v any) func(http.Header, []byte) error {
	return func(_ http.Header, data []byte) error { return json.Unmarshal(data, v) }
}

func (s *supabase) upload(ctx context.Context, name string, data []byte) (id string, err error) {
	r := s.object(http.MethodPost, "object/", name)
	r.body = data
	r.header = map[string]string{"Content-Type": "application/octet-stream", "Cache-Control": "no-store", "x-upsert": "true"}
	var made struct{ ID string }
	err = s.ask(ctx, r, into(&made))
	return made.ID, err
}

// Create cannot be an upload with x-upsert: false. Supabase looks for the name
// before the upload, not after it, so of several computers all may succeed. To
// move an object renames a row under a unique index, and only one of them can.
// The object keeps its ID, which tells later whose it is.
func (s *supabase) Create(ctx context.Context, name string, data []byte) error {
	if err := checkName(name); err != nil {
		return err
	}
	from := fresh + rand.Text()
	id, err := s.upload(ctx, from, data)
	if err != nil {
		return err
	} else if id == "" {
		return errors.New("this version of Supabase Storage does not tell the ID of an object, so Bonito cannot use it")
	}
	err = s.ask(ctx, s.send(http.MethodPost, "object/move", map[string]string{
		"bucketId": s.bucket, "sourceKey": s.prefix + from, "destinationKey": s.prefix + name,
	}), nil)
	if err == nil {
		return nil
	} else if ctx.Err() != nil {
		return unavailable(ctx.Err())
	}
	no := refused(err)
	// Without its source, a move that is still under way cannot succeed later.
	s.Delete(ctx, from)
	if !no.taken && !no.missing && !errors.Is(err, ErrUnavailable) {
		return err
	}
	there, asked := s.info(ctx, name)
	if asked == nil && there.ID == id {
		return nil
	} else if asked == nil {
		return ErrExists
	}
	return unavailable(err)
}

type info struct {
	ID   string
	Size *int64
}

func (s *supabase) info(ctx context.Context, name string) (there info, err error) {
	err = s.ask(ctx, s.object(http.MethodGet, "object/info/authenticated/", name), into(&there))
	if refused(err).missing {
		return there, missing(name)
	} else if err == nil && (there.ID == "" || there.Size == nil) {
		return there, errors.New("the storage does not tell the size and the ID of an object")
	}
	return there, err
}

func (s *supabase) Put(ctx context.Context, name string, data []byte) error {
	if err := checkName(name); err != nil {
		return err
	}
	_, err := s.upload(ctx, name, data)
	return err
}

func (s *supabase) Get(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	if length == 0 {
		_, err := s.Size(ctx, name)
		return nothing(), err
	}
	r := s.object(http.MethodGet, "object/authenticated/", name)
	r.probe = offset > 0 || length > 0
	body, err := s.get(ctx, r, offset, length)
	if r.probe && refused(err).status == http.StatusInternalServerError {
		// To Supabase a part beyond the end is an internal error too.
		size, asked := s.Size(ctx, name)
		if asked != nil {
			return nil, asked
		} else if offset >= size {
			return nothing(), nil
		}
		r.probe = false
		body, err = s.get(ctx, r, offset, length)
	}
	if refused(err).missing {
		return nil, missing(name)
	} else if refused(err).status == http.StatusRequestedRangeNotSatisfiable {
		return nothing(), nil // newer versions
	} else if err != nil {
		return nil, err
	}
	return body, nil
}

func (s *supabase) Size(ctx context.Context, name string) (int64, error) {
	there, err := s.info(ctx, name)
	if err != nil {
		return 0, err
	}
	return *there.Size, nil
}

func (s *supabase) Delete(ctx context.Context, name string) error {
	err := s.ask(ctx, s.object(http.MethodDelete, "object/", name), nil)
	if refused(err).missing {
		return nil
	}
	return err
}

type listed struct {
	HasNext    bool
	NextCursor string
	Objects    []struct {
		Name     string
		Created  time.Time `json:"created_at"`
		Metadata struct {
			Size int64
			ETag string
		}
	}
}

func (s *supabase) page(ctx context.Context, prefix, cursor string) (page listed, err error) {
	ask := map[string]any{"prefix": s.prefix + prefix, "limit": 1000}
	if cursor != "" {
		ask["cursor"] = cursor
	}
	err = s.ask(ctx, s.send(http.MethodPost, "object/list-v2/"+s.bucket, ask), func(_ http.Header, data []byte) error {
		page = listed{}
		return json.Unmarshal(data, &page)
	})
	return page, err
}

func (s *supabase) List(ctx context.Context, prefix, after string, fn func(Object) error) error {
	in := inOrder{after: after, fn: fn}
	cursor := ""
	if after != "" {
		cursor = base64.StdEncoding.EncodeToString([]byte("l:" + s.prefix + after))
	}
	page, err := s.page(ctx, prefix, cursor)
	if err != nil && after != "" && !errors.Is(err, ErrUnavailable) {
		// Only the cursors that Supabase makes are documented. Without one it takes longer.
		page, err = s.page(ctx, prefix, "")
	}
	some := false
	for {
		if err != nil {
			return err
		}
		for _, o := range page.Objects {
			some = true
			name := strings.TrimPrefix(o.Name, s.prefix)
			if strings.HasPrefix(name, fresh) && !strings.HasPrefix(prefix, fresh) {
				continue
			}
			if err := in.add(ctx, Object{name, o.Metadata.Size, md5In(o.Metadata.ETag)}); err != nil {
				return err
			}
		}
		if !page.HasNext {
			break
		} else if page.NextCursor == "" || len(page.Objects) == 0 || page.NextCursor == cursor {
			return errBadList
		}
		cursor = page.NextCursor
		page, err = s.page(ctx, prefix, cursor)
	}
	if !some {
		_, err = s.public(ctx) // a bucket that is gone looks empty
	}
	return err
}

func (s *supabase) public(ctx context.Context) (public bool, err error) {
	var bucket struct{ Public *bool }
	err = s.ask(ctx, request{method: http.MethodGet, path: "bucket/" + s.bucket, query: url.Values{"cacheNonce": {rand.Text()}}}, into(&bucket))
	if err == nil && bucket.Public == nil {
		err = errors.New("Supabase does not tell whether the bucket is private")
	}
	return err == nil && *bucket.Public, err
}

// prepare makes the bucket when there is none.
func (s *supabase) prepare(ctx context.Context) error {
	public, err := s.public(ctx)
	if refused(err).code == "NoSuchBucket" {
		err = s.ask(ctx, s.send(http.MethodPost, "bucket", map[string]any{"id": s.bucket, "name": s.bucket, "public": false}), nil)
		if err == nil || refused(err).taken {
			public, err = s.public(ctx)
		}
	}
	if err != nil {
		return err
	} else if public {
		return fmt.Errorf("the bucket %q is public, so anyone could read your files. Make it private in the Supabase dashboard, or use another bucket", s.bucket)
	}
	// Uploads that a crash left behind. To take one that is in use does no harm:
	// its Create fails.
	left, err := s.page(ctx, fresh, "")
	if err != nil {
		return err
	}
	for _, o := range left.Objects {
		if !o.Created.IsZero() && time.Since(o.Created) > 24*time.Hour {
			if err := s.Delete(ctx, strings.TrimPrefix(o.Name, s.prefix)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *supabase) confirm(context.Context, string) error { return nil }
