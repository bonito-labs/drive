package client

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// CopyProtocol is what a connection that carries a copy is upgraded to.
const CopyProtocol = "bonito-copy"

type upgraded struct {
	net.Conn
	in *bufio.Reader
}

func (u upgraded) Read(p []byte) (int, error) { return u.in.Read(p) }

// DialCopy opens the stream at path of the server cfg names, with cfg.Token. A
// refusal is an *api.Error.
func DialCopy(ctx context.Context, cfg Config, path string, header http.Header) (io.ReadWriteCloser, error) {
	u, err := url.Parse(strings.TrimRight(cfg.URL, "/"))
	if err != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || !onThisComputer(u.Hostname())) {
		return nil, api.Errorf(api.CodeInvalid, "A copy only goes over https://, or to this computer.")
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, api.Errorf(api.CodeUnavailable, "Cannot reach the Bonito server at %s.", u.Host)
	}
	conn := raw
	if u.Scheme == "https" {
		config := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
		if cfg.Fingerprint != "" {
			config = pin(cfg.Fingerprint)
			config.ServerName = host
		}
		secure := tls.Client(raw, config)
		if err := secure.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, api.Errorf(api.CodeUnavailable, "Cannot make a safe connection to %s: %v", u.Host, err)
		}
		conn = secure
	}
	fail := func(err error) (io.ReadWriteCloser, error) {
		conn.Close()
		return nil, err
	}
	lost := func() error {
		return api.Errorf(api.CodeUnavailable, "Lost the connection to the Bonito server at %s.", u.Host)
	}
	r, err := http.NewRequest(http.MethodGet, u.String()+path, nil)
	if err != nil {
		return fail(err)
	}
	for k, v := range header {
		r.Header[k] = v
	}
	r.Header.Set("Authorization", "Bearer "+cfg.Token)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", CopyProtocol)
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	if err := r.Write(conn); err != nil {
		return fail(lost())
	}
	in := bufio.NewReader(conn)
	resp, err := http.ReadResponse(in, r)
	if err != nil {
		return fail(lost())
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		var body struct {
			Error *api.Error `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, maxBodyDrain)).Decode(&body) != nil || body.Error == nil {
			return fail(api.Errorf(api.CodeUnavailable, "%s answered %d, and not as a Bonito server.", u.Host, resp.StatusCode))
		}
		return fail(body.Error)
	}
	conn.SetDeadline(time.Time{})
	return upgraded{conn, in}, nil
}

// JoinCopy spends the code of a bonito follow add line on the secret of a
// follower.
func JoinCopy(ctx context.Context, cfg Config, code, name string) (string, error) {
	out, err := post[struct {
		Secret string `json:"secret"`
	}](ctx, dial(cfg), "/v1/copy/join", map[string]string{"code": code, "name": name}, false)
	return out.Secret, err
}
