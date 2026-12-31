package remote

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

// s3 keeps objects in S3 or a service that speaks its protocol.
type s3 struct {
	web
	bucket string
	prefix string // of every key, "" or ending in a slash
}

// madeBy holds which call of Create made an object.
const madeBy = "X-Amz-Meta-Bonito"

func openS3(c Config) (*s3, error) {
	u, err := url.Parse(c.Address)
	if err != nil || u.Scheme != "s3" || u.Host == "" || u.User != nil {
		return nil, errors.New("a bucket looks like s3://NAME or s3://NAME/FOLDER?endpoint=https://...")
	}
	q := u.Query()
	for name := range q {
		if name != "region" && name != "endpoint" {
			return nil, fmt.Errorf("a bucket address takes region and endpoint, not %q", name)
		}
	}
	key, secret := strings.TrimSpace(c.AccessKey), strings.TrimSpace(c.SecretKey)
	if key == "" || secret == "" {
		return nil, errors.New("a bucket needs both the access key ID and the secret access key")
	}
	// Both become a part of the host that gets the requests.
	if !plain(u.Host) || !plain(q.Get("region")) {
		return nil, errors.New("the name and the region of a bucket have only letters, digits, dots and dashes")
	}
	b := &s3{web: newWeb(secret), bucket: u.Host}
	if b.prefix, err = folderPrefix(u.Path); err != nil {
		return nil, err
	}
	folder, err := folderPrefix(c.Folder)
	if err != nil {
		return nil, err
	}
	b.prefix += folder
	sign := signer{region: cmp.Or(q.Get("region"), "us-east-1"), key: key, secret: secret, token: strings.TrimSpace(c.SessionToken), now: time.Now}
	b.auth, b.read = sign.sign, b.refusal
	if endpoint := q.Get("endpoint"); endpoint != "" {
		e, err := url.Parse(endpoint)
		if err != nil || e.Scheme != "https" && e.Scheme != "http" || e.Host == "" || e.User != nil || e.RawQuery != "" || e.Fragment != "" {
			return nil, errors.New("the endpoint of a bucket looks like https://s3.example.com")
		} else if e.Scheme == "http" && !nearby(e.Hostname()) {
			return nil, errors.New("the endpoint of a bucket has to begin with https:// unless it is in your own network, else others could read your files on the way")
		}
		b.base = url.URL{Scheme: e.Scheme, Host: e.Host, Path: strings.TrimRight(e.Path, "/") + "/" + u.Host + "/"}
	} else if strings.Contains(u.Host, ".") {
		// The certificate of S3 is not valid for a name with a dot in front of it.
		b.base = url.URL{Scheme: "https", Host: "s3." + sign.region + ".amazonaws.com", Path: "/" + u.Host + "/"}
	} else {
		b.base = url.URL{Scheme: "https", Host: u.Host + ".s3." + sign.region + ".amazonaws.com", Path: "/"}
	}
	return b, nil
}

func plain(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune(".-_", r)
	})
}

// nearby reports whether host is this computer or one in the same network.
func nearby(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	host = strings.ToLower(host)
	return !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".lan") ||
		strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".home.arpa")
}

func (b *s3) refusal(res *http.Response, body []byte) *refusal {
	var problem struct{ Code, Message string }
	xml.Unmarshal(body, &problem)
	status := res.StatusCode
	r := &refusal{status: status, code: problem.Code, text: said(res, problem.Code, problem.Message)}
	r.missing = status == http.StatusNotFound && (r.code == "NoSuchKey" || res.Request.Method == http.MethodHead) // which has no code
	r.taken = status == http.StatusPreconditionFailed
	r.again = status >= 500 && status != http.StatusNotImplemented || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout ||
		slices.Contains([]string{"ConditionalRequestConflict", "OperationAborted", "RequestTimeout", "SlowDown"}, r.code)
	switch {
	case r.code == "RequestTimeTooSkewed":
	case status == http.StatusUnauthorized || status == http.StatusForbidden || slices.Contains([]string{"ExpiredToken", "InvalidToken", "TokenRefreshRequired"}, r.code):
		r.kind = ErrRefused
	case status == http.StatusInsufficientStorage || slices.Contains([]string{"XMinioStorageFull", "XMinioAdminBucketQuotaExceeded", "QuotaExceeded"}, r.code):
		r.kind = ErrFull
	}
	why := ""
	switch {
	case r.code == "NoSuchBucket":
		why = fmt.Sprintf("there is no bucket %q there. Create a private one first, or correct its name", b.bucket)
	case r.code == "InvalidAccessKeyId" || r.code == "SignatureDoesNotMatch":
		why = "the storage refuses the keys. Copy the access key ID and the secret access key again"
	case r.code == "RequestTimeTooSkewed":
		why = "the clock of this computer is wrong. Set it, then try again"
	case status/100 == 3 || r.code == "AuthorizationHeaderMalformed" || r.code == "IllegalLocationConstraintException":
		why = fmt.Sprintf("the bucket %q is in another region. Add its region to the address, as in s3://%s?region=eu-west-1", b.bucket, b.bucket)
		if region := res.Header.Get("X-Amz-Bucket-Region"); region != "" {
			why = fmt.Sprintf("the bucket %q is in the region %s. Use s3://%s?region=%s", b.bucket, region, b.bucket, region)
		}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		why = fmt.Sprintf("these keys may not do that in the bucket %q. They need to read, write, delete and list", b.bucket)
	case status == http.StatusNotImplemented:
		why = noCreate
	}
	if why != "" {
		r.text = why + " (" + r.text + ")"
	}
	return r
}

func (b *s3) object(method, name string) request {
	return request{method: method, path: b.prefix + name}
}

func (b *s3) Create(ctx context.Context, name string, data []byte) error {
	if err := checkName(name); err != nil {
		return err
	}
	r, id := b.object(http.MethodPut, name), rand.Text()
	r.body, r.header = data, map[string]string{"If-None-Match": "*", madeBy: id}
	err := b.ask(ctx, r, nil)
	if err == nil || !refused(err).taken && !errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
		return err
	}
	// It may be this very call that took the name, with an answer that got lost.
	maker, asked := b.maker(ctx, name)
	if asked != nil {
		return unavailable(err)
	} else if maker == id {
		return nil
	}
	return ErrExists
}

func (b *s3) maker(ctx context.Context, name string) (id string, err error) {
	err = b.ask(ctx, b.object(http.MethodHead, name), func(h http.Header, _ []byte) error {
		id = h.Get(madeBy)
		return nil
	})
	return id, err
}

func (b *s3) Put(ctx context.Context, name string, data []byte) error {
	if err := checkName(name); err != nil {
		return err
	}
	r := b.object(http.MethodPut, name)
	r.body = data
	return b.ask(ctx, r, nil)
}

func (b *s3) Get(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	if length == 0 {
		_, err := b.Size(ctx, name)
		return nothing(), err
	}
	body, err := b.get(ctx, b.object(http.MethodGet, name), offset, length)
	if refused(err).missing {
		return nil, missing(name)
	} else if refused(err).status == http.StatusRequestedRangeNotSatisfiable {
		return nothing(), nil
	} else if err != nil {
		return nil, err
	}
	return body, nil
}

func (b *s3) Size(ctx context.Context, name string) (size int64, err error) {
	err = b.try(ctx, b.object(http.MethodHead, name), func(res *http.Response) error {
		size = res.ContentLength
		return res.Body.Close()
	})
	if refused(err).missing {
		return 0, missing(name)
	} else if err == nil && size < 0 {
		return 0, errors.New("the storage does not tell the size of an object")
	}
	return size, err
}

func (b *s3) Delete(ctx context.Context, name string) error {
	err := b.ask(ctx, b.object(http.MethodDelete, name), nil)
	if refused(err).missing {
		return nil
	}
	return err
}

func (b *s3) List(ctx context.Context, prefix, after string, fn func(Object) error) error {
	query := url.Values{"list-type": {"2"}, "prefix": {b.prefix + prefix}}
	if after != "" {
		query.Set("start-after", b.prefix+after)
	}
	in := inOrder{after: after, fn: fn}
	for {
		var page struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []struct {
				Key  string
				Size int64
				ETag string
			}
			IsTruncated           bool
			NextContinuationToken string
		}
		err := b.ask(ctx, request{method: http.MethodGet, query: query}, func(_ http.Header, data []byte) error {
			page.Contents = nil
			return xml.Unmarshal(data, &page)
		})
		if err != nil {
			return err
		}
		for _, o := range page.Contents {
			if err := in.add(ctx, Object{strings.TrimPrefix(o.Key, b.prefix), o.Size, md5In(o.ETag)}); err != nil {
				return err
			}
		}
		if !page.IsTruncated {
			return nil
		} else if page.NextContinuationToken == "" || len(page.Contents) == 0 {
			return errBadList
		}
		query.Set("continuation-token", page.NextContinuationToken)
	}
}

var errBadList = errors.New("the storage does not list its objects completely and in order, so Bonito cannot use it")

// inOrder hands on a listing and makes sure of its order.
type inOrder struct {
	after, last string
	fn          func(Object) error
}

func (in *inOrder) add(ctx context.Context, o Object) error {
	if o.Name <= in.last && in.last != "" {
		return errBadList
	}
	in.last = o.Name
	if o.Name <= in.after {
		return nil
	}
	return errors.Join(in.fn(o), ctx.Err())
}

func (b *s3) prepare(context.Context) error { return nil }

// confirm finds out more about an object that Create has made.
func (b *s3) confirm(ctx context.Context, name string) error {
	if id, err := b.maker(ctx, name); err != nil {
		return err
	} else if id == "" {
		return errors.New("this storage does not keep the metadata of objects, so Bonito cannot use it")
	}
	stranger := b.web
	stranger.auth = nil
	err := stranger.ask(ctx, b.object(http.MethodGet, name), nil)
	if err == nil {
		return fmt.Errorf("anyone can read the bucket %q without a key. Make it private, or use another bucket", b.bucket)
	} else if errors.Is(err, ErrUnavailable) {
		return err
	}
	return nil
}
