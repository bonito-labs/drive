package cli

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
)

func init() {
	register(Command{Name: "connect sandbox", Summary: "Let an agent in a sandbox or the cloud use a drive for a while", Run: connectSandbox})
}

type sandboxAccess struct {
	URL     string    `json:"url"`
	Drive   string    `json:"drive"`
	Token   string    `json:"token"`
	TokenID string    `json:"token_id"`
	MCP     string    `json:"mcp"`
	Expires time.Time `json:"expires"`
	// For a server with its own certificate. ConnectTo is in the form curl takes.
	Certificate string `json:"certificate,omitempty"`
	ConnectTo   string `json:"connect_to,omitempty"`
}

func connectSandbox(ctx context.Context, env Env, args []string) error {
	set := flags("connect sandbox")
	drive := set.String("drive", "", "the `drive` it may use")
	folder := set.String("folder", "", "limit it to this `folder` of the drive")
	readOnly := set.Bool("read-only", false, "let it read but not change files")
	ttl := set.Duration("ttl", sandboxTTL, "`time` until the access ends, at most 168h")
	label := set.String("label", "Sandbox", "`name` shown beside every change it makes")
	address := set.String("url", "", "`address` at which the sandbox reaches the server")
	insecure := set.Bool("insecure", false, "allow http:// to another computer")
	asJSON := set.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, set, args, "connect sandbox [options]", 0); !ok {
		return err
	}
	empty := ""
	set.Visit(func(f *flag.Flag) {
		if f.Value.String() == "" {
			empty = f.Name
		}
	})
	if empty != "" {
		return Usagef("--%s is empty.", empty)
	}
	if *ttl <= 0 {
		return Usagef("--ttl must be more than zero, such as 1h.")
	}
	p := &drivePicker{env: env, command: "connect sandbox", drive: drive}
	if err := p.cut(ctx, folder); err != nil {
		return err
	}
	server, info, account, err := pickDrive(ctx, env, *drive)
	if err != nil {
		return err
	}
	at := strings.TrimRight(*address, "/")
	if at == "" {
		at = strings.TrimRight(server.URL, "/")
	}
	u, err := url.Parse(at)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(at, `'"\$`+"`") {
		return Usagef("--url looks like https://host:port.")
	}
	at = baseURL(u)
	var own *x509.Certificate
	switch local := onThisComputer(at); {
	case local && *address == "":
		return fmt.Errorf("The server is at %s, which only this computer can reach. Add --url with the address the sandbox can use: http://host.docker.internal:%s for a container on this computer, or the public address of the server.",
			clean(at), clean(u.Port()))
	case !*insecure && u.Hostname() != "host.docker.internal" && unencrypted(at):
		return errors.New("http:// is not encrypted, so others on the network could read your files. Use https://, or add --insecure.")
	case u.Scheme == "https":
		if own, err = ownCertificate(ctx, env, server, at); err != nil {
			return err
		}
	}
	certificate, connectTo := "", ""
	if own != nil {
		if at, connectTo, err = askedAs(at, own); err != nil {
			return err
		}
		certificate = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: own.Raw}))
	}

	grant := api.Grant{Drive: info.ID, Folder: strings.Trim(*folder, "/"), Write: info.Write && !*readOnly}
	made, err := account.CreateToken(ctx, api.TokenRequest{Label: *label, Kind: api.SandboxToken, TTL: *ttl, Grants: []api.Grant{grant}})
	if err != nil {
		return err
	}
	out := sandboxAccess{URL: at, Drive: info.ID, Token: made.Secret, TokenID: made.Info.ID, MCP: at + "/mcp?drive=" + info.ID, Expires: time.Now().Add(*ttl),
		Certificate: certificate, ConnectTo: connectTo}
	if made.Info.Expires != nil {
		out.Expires = *made.Info.Expires
	}
	out.Expires = out.Expires.UTC().Truncate(time.Second)
	if *asJSON {
		return printJSON(env.Stdout, out)
	}
	fmt.Fprintf(env.Stderr, "Paste this into the sandbox, or set the three variables there. It can use %s until %s.\nTo end it sooner: bonito token revoke %s\n\n",
		clean(access([]api.Grant{grant}, map[string]string{info.ID: info.Name})), stamp(out.Expires), clean(out.TokenID))
	until := out.Expires.Format("2006-01-02 15:04")
	if own == nil {
		fmt.Fprintf(env.Stdout, sandboxShell, until, out.URL, clean(out.Drive), clean(out.Token))
		return nil
	}
	curl := `--cacert "$HOME/.bonito/server.pem"`
	if connectTo != "" {
		curl += " --connect-to '" + connectTo + "'"
	}
	fmt.Fprintf(env.Stdout, sandboxPinned, until, out.URL, clean(out.Drive), clean(out.Token), certificate, curl)
	return nil
}

// ownCertificate is the certificate a sandbox has to be given for the server at
// address: nil when an authority vouches for it. It is only taken over a
// connection that shows the key pinned for this server.
func ownCertificate(ctx context.Context, env Env, server config.Server, address string) (*x509.Certificate, error) {
	_, trusted, unseen := client.Certificate(ctx, address)
	if unseen == nil && trusted {
		return nil, nil
	}
	want, from := server.Fingerprint, server.URL
	if want == "" {
		// A sign-in on the server's own computer pins nothing. The server says
		// which certificate it shows others over that connection.
		if state, err := serverShare(ctx, server, nil); err == nil {
			want, from = state.Fingerprint, state.URL
		}
	}
	switch {
	case want == "" && unseen != nil:
		// An address such as host.docker.internal may mean nothing here.
		return nil, nil
	case want == "":
		return nil, errors.New("That address has a certificate of its own, and it is not one known to be your server's. Give the address bonito status shows, or one with a certificate that browsers accept.")
	case unseen == nil:
		from = address
	}
	u, err := url.Parse(from)
	if err != nil {
		return nil, err
	}
	dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{
		ServerName: u.Hostname(), MinVersion: tls.VersionTLS12,
		// The pinned key takes the place of an authority's word.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 || !strings.EqualFold(client.Fingerprint(state.PeerCertificates[0]), want) {
				return client.ErrIdentity
			}
			return nil
		},
	}}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), "443")))
	switch {
	case errors.Is(err, client.ErrIdentity):
		return nil, fmt.Errorf("The certificate at %s is not your server's. Someone may be in between, or it is another server.", clean(from))
	case err != nil:
		return nil, fmt.Errorf("Cannot reach your server at %s to get its certificate: %v", clean(from), err)
	}
	defer conn.Close()
	return conn.(*tls.Conn).ConnectionState().PeerCertificates[0], nil
}

// askedAs gives the address to ask for, under a name the certificate holds, and
// the curl option that still connects to the one given.
func askedAs(address string, cert *x509.Certificate) (asked, connectTo string, err error) {
	u, err := url.Parse(address)
	if err != nil {
		return "", "", err
	}
	if cert.VerifyHostname(u.Hostname()) == nil {
		return address, "", nil
	}
	// Every certificate the server makes holds localhost.
	if cert.VerifyHostname("localhost") != nil {
		return "", "", fmt.Errorf("The server's certificate does not name %s. Give --url an address it does name.", clean(u.Hostname()))
	}
	port := cmp.Or(u.Port(), "443")
	connectTo = "localhost:" + port + ":" + net.JoinHostPort(u.Hostname(), port)
	u.Host = net.JoinHostPort("localhost", port)
	return u.String(), connectTo, nil
}

// sandboxStart keeps the token out of the arguments of curl, which every user of
// the computer can read. The files are private from the start, and the umask of
// the shell stays as it was.
const sandboxStart = `export BONITO_URL='%[2]s' BONITO_DRIVE='%[3]s' BONITO_TOKEN='%[4]s'
(umask 077
mkdir -p "$HOME/.bonito" && cd "$HOME/.bonito" && rm -f curl server.pem mcp.sh || exit
cat >curl <<'END'
header = "Authorization: Bearer %[4]s"
END
`

// The words are in a here-document because an interactive zsh takes a pasted #
// for a command.
const sandboxShell = sandboxStart + `)
bonito_drive() { curl -sS --fail-with-body -K "$HOME/.bonito/curl" "$@"; }
bonito_api="$BONITO_URL/v1/drives/$BONITO_DRIVE"
: <<'END'
Bonito Drive, a drive shared with people and other agents. This access ends %[1]s UTC.

Claude Code:
  claude mcp add --transport http bonito "$BONITO_URL/mcp?drive=$BONITO_DRIVE" --header 'Authorization: Bearer ${BONITO_TOKEN}'
Codex:
  codex mcp add bonito --url "$BONITO_URL/mcp?drive=$BONITO_DRIVE" --bearer-token-env-var BONITO_TOKEN
Start the agent in this shell, as it takes the token from BONITO_TOKEN.
` + sandboxCurl

// MCP clients cannot be told to connect elsewhere than the name they check, and
// some pass on no variables, so curl carries MCP for them, with all it needs
// written out.
const sandboxPinned = sandboxStart + `cat >server.pem <<'END'
%[5]sEND
cat >mcp.sh <<'END'
while IFS= read -r line; do
  reply=$(printf %%s "$line" | curl -sS --fail-with-body -K "$HOME/.bonito/curl" %[6]s \
    -H 'Content-Type: application/json' \
    -H 'Accept: application/json, text/event-stream' --data-binary @- '%[2]s/mcp?drive=%[3]s') || { echo "$reply" >&2; exit 1; }
  [ -z "$reply" ] || printf '%%s\n' "$reply"
done
END
)
bonito_drive() { curl -sS --fail-with-body -K "$HOME/.bonito/curl" %[6]s "$@"; }
bonito_api="$BONITO_URL/v1/drives/$BONITO_DRIVE"
: <<'END'
Bonito Drive, a drive shared with people and other agents. This access ends %[1]s UTC.
Use bonito_drive or the MCP server below: they check the server's own certificate.

Claude Code:
  claude mcp add bonito -- sh "$HOME/.bonito/mcp.sh"
Codex:
  codex mcp add bonito -- sh "$HOME/.bonito/mcp.sh"
` + sandboxCurl

const sandboxCurl = `With only curl:
  bonito_drive "$bonito_api/entries?recursive=true"               list
  bonito_drive "$bonito_api/files/notes/plan.md"                  read
  bonito_drive "$bonito_api/grep" -H 'Content-Type: application/json' -d '{"pattern": "TODO"}'   search
  bonito_drive -T plan.md "$bonito_api/files/notes/plan.md"       write a new file
  To change a file add ?base=REV to that, with the rev that list shows.
END
`
