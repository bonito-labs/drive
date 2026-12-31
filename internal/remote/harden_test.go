package remote

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"
)

func says(status int, body string) func(http.ResponseWriter, *http.Request, http.HandlerFunc) bool {
	return func(w http.ResponseWriter, _ *http.Request, _ http.HandlerFunc) bool {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
		return true
	}
}

func TestKindsOfRefusal(t *testing.T) {
	xml := func(code string) string { return "<Error><Code>" + code + "</Code></Error>" }
	for _, c := range []struct {
		s3     bool
		status int
		body   string
		want   error // nil for neither
	}{
		{false, 401, `{"message":"Invalid API key"}`, ErrRefused},
		{false, 400, `{"statusCode":"403","error":"Unauthorized","message":"Invalid Compact JWS"}`, ErrRefused},
		{false, 400, `{"statusCode":"400","error":"InvalidJWT","code":"InvalidJWT","message":"jwt expired"}`, ErrRefused},
		{false, 400, `{"statusCode":"400","error":"InvalidJWT","message":"jwt expired"}`, ErrRefused},
		{false, 402, `{"message":"restricted: exceed_storage_size_quota"}`, ErrFull},
		{false, 400, `{"statusCode":"503","code":"DatabaseReadOnly","error":"DatabaseReadOnly","message":"read-only mode"}`, ErrFull},
		{false, 400, `{"statusCode":"413","code":"EntityTooLarge","error":"Payload too large","message":"too large"}`, nil},
		{false, 540, ``, ErrPaused},
		{false, 503, ``, nil},
		{true, 401, xml("Unauthorized"), ErrRefused},
		{true, 403, xml("AccessDenied"), ErrRefused},
		{true, 403, xml("InvalidAccessKeyId"), ErrRefused},
		{true, 400, xml("ExpiredToken"), ErrRefused},
		{true, 400, xml("InvalidToken"), ErrRefused},
		{true, 403, xml("RequestTimeTooSkewed"), nil}, // the clock is wrong and not the key
		{true, 507, xml("XMinioStorageFull"), ErrFull},
		{true, 400, xml("XMinioAdminBucketQuotaExceeded"), ErrFull},
		{true, 503, xml("SlowDown"), nil},
	} {
		f := newFake()
		o := f.openSupabase
		if c.s3 {
			o = f.openS3
		}
		bucket := o(t)
		f.trouble = says(c.status, c.body)
		for call, err := range map[string]error{
			"create": bucket.Create(t.Context(), "a", []byte("x")),
			"list":   bucket.List(t.Context(), "a", "", func(Object) error { return nil }),
		} {
			if err == nil || errors.Is(err, ErrRefused) != (c.want == ErrRefused) || errors.Is(err, ErrFull) != (c.want == ErrFull) || errors.Is(err, ErrPaused) != (c.want == ErrPaused) {
				t.Errorf("%s with %d %s: %v, want %v", call, c.status, c.body, err, c.want)
			}
			if c.want == ErrRefused && errors.Is(err, ErrUnavailable) {
				t.Errorf("%s with %d %s: a clear answer is taken for none", call, c.status, c.body)
			}
		}
	}
}

// A key that is withdrawn after a request without an answer: the change may be there.
func TestRefusedAfterNoAnswer(t *testing.T) {
	both(t, func(t *testing.T, f *fake, o Objects) {
		first := true
		f.trouble = func(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool {
			if first && isCreate(r) {
				first = false
				return lose(w, r, serve)
			}
			return !first && says(401, "")(w, r, serve)
		}
		if err := o.Create(t.Context(), "a", []byte("x")); !errors.Is(err, ErrRefused) || !errors.Is(err, ErrUnavailable) {
			t.Error(err)
		}
	})
}

// Newer versions of Supabase Storage answer 416 where older ones answered 500.
func TestPartBeyondTheEnd(t *testing.T) {
	f := newFake()
	o := f.openSupabase(t)
	if err := o.Create(t.Context(), "a", []byte("0123")); err != nil {
		t.Fatal(err)
	}
	f.trouble = says(416, `{"statusCode":"416","code":"InvalidRange","error":"invalid_range","message":"invalid range provided"}`)
	if got, err := part(o, t.Context(), "a", 4, 10); err != nil || len(got) > 0 {
		t.Errorf("%q %v", got, err)
	}
}

func TestS3Addresses(t *testing.T) {
	for address, want := range map[string]string{
		"s3://b?endpoint=http://127.0.0.1:9000":          "http://127.0.0.1:9000/b/",
		"s3://b?endpoint=http://localhost:9000":          "http://localhost:9000/b/",
		"s3://b?endpoint=http://[::1]:9000":              "http://[::1]:9000/b/",
		"s3://b?endpoint=http://192.168.1.5:9000":        "http://192.168.1.5:9000/b/",
		"s3://b?endpoint=http://minio:9000":              "http://minio:9000/b/",
		"s3://b?endpoint=http://nas.local:9000":          "http://nas.local:9000/b/",
		"s3://b?endpoint=http://s3.example.com":          "",
		"s3://b?endpoint=http://8.8.8.8":                 "",
		"s3://b?endpoint=https://s3.example.com":         "https://s3.example.com/b/",
		"s3://b?region=x.example.com/":                   "",
		"s3://b?region=x.example.com%23":                 "",
		"s3://b:99":                                      "",
		"s3://my.bucket?region=eu-1":                     "https://s3.eu-1.amazonaws.com/my.bucket/", // no certificate has my.bucket.s3...
		"s3://my.bucket?endpoint=https://s3.example.com": "https://s3.example.com/my.bucket/",
	} {
		o, err := Open(t.Context(), Config{Address: address, AccessKey: "a", SecretKey: "b"})
		if want == "" && err == nil || want != "" && (err != nil || o.(*s3).base.String() != want) {
			t.Errorf("%s: %v %v, want %q", address, o, err, want)
		}
	}
}

func TestLeftUploadsCanBeFound(t *testing.T) {
	f := newFake()
	o := f.openSupabase(t)
	f.objects["my folder/.new/x"] = fakeObject{data: []byte("x"), made: time.Now()}
	if got := list(t, o, "", ""); len(got) != 0 {
		t.Error(got)
	}
	if got := list(t, o, Scratch[1], ""); !slices.Equal(got, []string{".new/x"}) {
		t.Error(got)
	}
}
