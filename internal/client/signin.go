package client

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Link is an address with a one-use code, as a person copies it.
type Link struct{ URL, Kind, Code, Fingerprint string } // Kind: join, signin or device

const (
	codeLength        = 43 // of a join or sign-in code
	userCodeLength    = 8
	fingerprintLength = 52

	longestWait = 11 * time.Minute // a request to sign in lasts 10
)

// ParseLink takes a link apart. The URL is the server's address.
func ParseLink(s string) (Link, error) {
	wrong := api.Errorf(api.CodeInvalid, "That is not a Bonito link. Copy the whole link, from https to the last character.")
	cut := api.Errorf(api.CodeInvalid, "That link is cut off. Copy the whole link again.")
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		return Link{}, wrong
	}
	path := strings.TrimRight(u.Path, "/")
	at := strings.LastIndexByte(path, '/')
	if at < 0 {
		return Link{}, wrong
	}
	l := Link{Kind: path[at+1:]}
	var pinned bool
	l.Code, l.Fingerprint, pinned = strings.Cut(u.Fragment, ".")
	short := false
	switch l.Kind {
	case "join", "signin", "follow":
		short = len(l.Code) < codeLength
		if len(l.Code) > codeLength {
			return Link{}, wrong
		}
	case "device":
		n := len(strings.ReplaceAll(l.Code, "-", ""))
		short = n < userCodeLength
		if n > userCodeLength {
			return Link{}, wrong
		}
	default:
		return Link{}, wrong
	}
	if short || pinned && len(l.Fingerprint) < fingerprintLength {
		return Link{}, cut
	}
	if len(l.Fingerprint) > fingerprintLength {
		return Link{}, wrong
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment, u.RawFragment, u.User = path[:at], "", "", "", "", nil
	l.URL = u.String()
	return l, nil
}

// Fingerprint names a certificate by its key, so that a renewed certificate for
// the same key keeps it.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return strings.ToLower(base32Plain.EncodeToString(sum[:]))
}

// ErrIdentity is a server that does not have the key this computer expects.
var ErrIdentity error = api.Errorf(api.CodeForbidden,
	"The server's identity has changed, so someone may be in between. Nothing was sent. Ask for a new link.")

// PinnedTLS applies the join key check to an outbound relay connection.
func PinnedTLS(fingerprint string) *tls.Config { return pin(fingerprint) }

// pin makes TLS accept one key and nothing else. It takes the place of the
// certificate authorities, which do not vouch for a server's own certificate.
func pin(fingerprint string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true,
		// Unlike VerifyPeerCertificate this also runs when a session is resumed.
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 || Fingerprint(state.PeerCertificates[0]) != fingerprint {
				return ErrIdentity
			}
			return nil
		},
	}
}

func onThisComputer(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// Certificate reports the fingerprint of the certificate the server at address
// shows, and whether this computer trusts it without one.
func Certificate(ctx context.Context, address string) (fingerprint string, trusted bool, err error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", false, api.Errorf(api.CodeInvalid, "Only an address that starts with https:// has a certificate.")
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "443"
	}
	dialer := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second},
		// Nothing is sent: this only looks, and checks the certificate itself below.
		Config: &tls.Config{ServerName: host, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
	}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return "", false, api.Errorf(api.CodeUnavailable, "Cannot reach the Bonito server at %s. Check that it is running and that this computer can connect to it.", u.Host)
	}
	defer conn.Close()
	chain := conn.(*tls.Conn).ConnectionState().PeerCertificates
	between := x509.NewCertPool()
	for _, cert := range chain[1:] {
		between.AddCert(cert)
	}
	_, err = chain[0].Verify(x509.VerifyOptions{DNSName: host, Intermediates: between})
	return Fingerprint(chain[0]), err == nil, nil
}

// SignInLink makes a link that signs another computer or browser in as you, once.
func SignInLink(ctx context.Context, cfg Config, ttl time.Duration) (api.SignInLink, error) {
	return post[api.SignInLink](ctx, dial(cfg), "/v1/session/links", map[string]time.Duration{"ttl": ttl}, false)
}

// Redeem spends the code of a sign-in link on a token for this computer.
func Redeem(ctx context.Context, cfg Config, code, label string) (api.NewToken, error) {
	out, err := post[struct {
		Token api.NewToken `json:"token"`
	}](ctx, dial(cfg), "/v1/session", map[string]string{"code": code, "label": label}, false)
	return out.Token, err
}

// StartDevice asks to sign this computer in. A person approves it elsewhere.
func StartDevice(ctx context.Context, cfg Config, label string) (api.DeviceStart, error) {
	return post[api.DeviceStart](ctx, dial(cfg), "/v1/device", map[string]string{"label": label}, false)
}

// FinishDevice waits for the answer to StartDevice.
func FinishDevice(ctx context.Context, cfg Config, start api.DeviceStart) (api.NewToken, error) {
	cfg.Patience = -1 // the loop asks again
	c := dial(cfg)
	every := time.Duration(start.Interval) * time.Second
	if every <= 0 {
		every = 2 * time.Second
	}
	// The server says when the request has expired. This clock may not agree
	// with its clock, so it only ends the wait for a server that says nothing.
	waiting, stop := context.WithTimeout(ctx, longestWait)
	defer stop()
	expired := api.Errorf(api.CodeNotFound, "Nobody approved this computer in time. Start the sign-in again.")
	for {
		made, err := post[api.NewToken](ctx, c, "/v1/device/token", map[string]string{"device_code": start.DeviceCode}, false)
		switch api.CodeOf(err) {
		case api.CodeUnavailable, api.CodeRateLimited:
		default:
			return made, err
		}
		select {
		case <-time.After(every):
		case <-waiting.Done():
			if ctx.Err() != nil {
				return api.NewToken{}, ctx.Err()
			}
			return api.NewToken{}, expired
		}
	}
}

// Device describes a computer that waits for approval.
func Device(ctx context.Context, cfg Config, userCode string) (api.DeviceRequest, error) {
	return fetch[api.DeviceRequest](ctx, dial(cfg), get("/v1/device/"+seg(userCode), nil))
}

// DecideDevice lets a waiting computer in as you, or turns it away.
func DecideDevice(ctx context.Context, cfg Config, userCode string, approve bool) error {
	return dial(cfg).do(ctx, http.MethodPost, "/v1/device/"+seg(userCode), map[string]bool{"approve": approve})
}

// PreviewInvite says what an invite offers, without spending it.
func PreviewInvite(ctx context.Context, cfg Config, code string) (api.InvitePreview, error) {
	return post[api.InvitePreview](ctx, dial(cfg), "/v1/join/preview", map[string]string{"code": code}, true)
}

// Join uses an invite, as the person cfg.Token stands for or else as somebody
// new called name. label names this computer's new token.
func Join(ctx context.Context, cfg Config, code, name, label string) (api.Joined, error) {
	return post[api.Joined](ctx, dial(cfg), "/v1/join", map[string]string{"code": code, "name": name, "label": label}, false)
}
