// Package cloud knows which storage this computer keeps its drives in together
// with the owner's other computers, and how the connection to it is.
package cloud

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/bonito-labs/drive/internal/privatefile"
)

// Settings say where the storage is and hold the key to it. The key has full
// power over the data, so nothing but Save writes it anywhere.
type Settings struct {
	Address string `json:"address"`          // of a Supabase project, or s3://...
	KeyID   string `json:"key_id,omitempty"` // of S3
	Key     string `json:"key"`
}

func (s Settings) String() string       { return s.Address }
func (s Settings) GoString() string     { return s.Address }
func (s Settings) LogValue() slog.Value { return slog.StringValue(s.Address) }

// S3 reports whether the storage speaks the protocol of S3.
func (s Settings) S3() bool { return strings.HasPrefix(s.Address, "s3://") }

// Name is what a person calls the storage at an address.
func Name(address string) string {
	if u, err := url.Parse(address); err == nil && u.Host != "" {
		return u.Host
	}
	return address
}

const supabaseHost = ".supabase.co"

var errAddress = errors.New("The project URL looks like https://abcdefgh.supabase.co. An S3 address looks like s3://NAME?region=REGION&endpoint=https://HOST.")

// ParseAddress reads what a person typed or copied from the dashboard.
func ParseAddress(typed string) (string, error) {
	typed = strings.Trim(strings.TrimSpace(typed), `'"`)
	if strings.HasPrefix(typed, "sb_") || strings.HasPrefix(typed, "eyJ") {
		return "", errors.New("That is a key and not an address. If you typed it as part of a command, your shell may have saved it. Make a new key in the project and delete that one.")
	}
	if strings.HasPrefix(typed, "s3://") {
		return parseS3(typed)
	}
	if typed != "" && !strings.Contains(typed, "://") {
		typed = "https://" + typed
	}
	u, err := url.Parse(typed)
	if err != nil || u.Host == "" || u.User != nil || !encrypted(u) {
		return "", errAddress
	}
	host := strings.ToLower(u.Host)
	if host == "supabase.com" || host == "app.supabase.com" {
		_, rest, _ := strings.Cut(u.Path, "/project/")
		ref, _, _ := strings.Cut(rest, "/")
		if ref == "" || strings.ContainsFunc(ref, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
			return "", errAddress
		}
		host = ref + supabaseHost
	} else if u.Scheme == "https" && u.Port() == "" && !strings.ContainsAny(host, ".:") && host != "localhost" {
		// Someone typed the ID of the project, which has 20 letters, or something else.
		if len(host) != 20 || strings.ContainsFunc(host, func(r rune) bool { return r < 'a' || r > 'z' }) {
			return "", errAddress
		}
		host += supabaseHost
	}
	return u.Scheme + "://" + host, nil
}

func parseS3(typed string) (string, error) {
	u, err := url.Parse(typed)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", errAddress
	}
	q := u.Query()
	for name := range q {
		if name != "region" && name != "endpoint" {
			return "", errors.New("An S3 address takes only region and endpoint. Give the keys when Bonito asks for them.")
		}
	}
	if at := q.Get("endpoint"); at != "" {
		if e, err := url.Parse(at); err != nil || e.Host == "" || e.User != nil || e.RawQuery != "" || !encrypted(e) {
			return "", errors.New("The endpoint of an S3 address looks like https://s3.example.com.")
		}
	}
	u.Path, u.RawQuery = strings.TrimRight(u.Path, "/"), q.Encode()
	return u.String(), nil
}

// encrypted lets http:// through only to this computer.
func encrypted(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}

var errPublishable = errors.New("That is the publishable key, which cannot open the storage. Copy the secret key: in the Supabase dashboard, open Project Settings, then API Keys. It starts with sb_secret_.")

// Check finds a key that cannot work without asking the storage. Its errors
// never repeat the key.
func (s Settings) Check() error {
	if s.Key == "" || s.S3() && s.KeyID == "" {
		return errors.New("No key was given.")
	}
	if strings.ContainsFunc(s.Key+s.KeyID, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return errors.New("The key has a space or another character that no key has. Copy it again.")
	}
	if s.S3() {
		return nil
	}
	hosted := strings.HasSuffix(s.Address, supabaseHost)
	switch {
	case strings.HasPrefix(s.Key, "sb_publishable_"):
		return errPublishable
	case strings.HasPrefix(s.Key, "sb_secret_"):
		return nil
	case strings.HasPrefix(s.Key, "eyJ"):
		role, ref := legacyKey(s.Key)
		if role == "anon" {
			return errPublishable
		}
		if role == "service_role" {
			if hosted && ref != "" && ref+supabaseHost != Name(s.Address) {
				return errors.New("That key belongs to another project. Copy the URL and the secret key from the same one.")
			}
			return nil
		}
	case !hosted:
		return nil
	}
	return errors.New("That is not the secret key of a project. In the Supabase dashboard, open Project Settings, then API Keys. The secret key starts with sb_secret_.")
}

// legacyKey reads what an older key says about itself.
func legacyKey(key string) (role, ref string) {
	parts := strings.Split(key, ".")
	if len(parts) != 3 {
		return "", ""
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return "", ""
	}
	var claims struct{ Role, Ref string }
	if json.Unmarshal(data, &claims) != nil {
		return "", ""
	}
	return claims.Role, claims.Ref
}

// keyFile is with the sign-ins of this computer and not in the data folder,
// which is what gets copied, backed up and moved.
func keyFile(home, data string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(data)))
	return filepath.Join(home, "cloud", hex.EncodeToString(sum[:8])+".json")
}

// HasKey reports whether a folder is a home that Save kept settings in.
func HasKey(home string) bool {
	found, _ := os.ReadDir(filepath.Join(home, "cloud"))
	for _, e := range found {
		if !e.Type().IsRegular() || !keyName(e.Name()) {
			continue
		}
		if raw, err := os.ReadFile(filepath.Join(home, "cloud", e.Name())); err == nil && IsKey(e.Name(), raw) {
			return true
		}
	}
	return false
}

func keyName(name string) bool {
	name, ok := strings.CutSuffix(name, ".json")
	_, err := hex.DecodeString(name)
	return ok && err == nil && len(name) == 16
}

// IsKey reports whether a file in the folder cloud of a home is one that Save made.
func IsKey(name string, content []byte) bool {
	var s Settings
	return keyName(name) && json.Unmarshal(content, &s) == nil && s.Key != ""
}

// Save keeps the settings for a data folder where only this user can read them.
func Save(home, data string, s Settings) error {
	name := keyFile(home, data)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if err := privatefile.Mkdir(filepath.Dir(name)); err != nil {
		return err
	}
	return writeJSON(name, s)
}

// Load returns fs.ErrNotExist when there are none.
func Load(home, data string) (Settings, error) {
	var s Settings
	raw, err := os.ReadFile(keyFile(home, data))
	if err != nil {
		return s, err
	}
	if json.Unmarshal(raw, &s) != nil {
		return Settings{}, errors.New("The saved key for the storage of this computer is damaged. Run bonito cloud connect and enter it again.")
	}
	return s, nil
}

// Forget removes the settings of a data folder.
func Forget(home, data string) error { return remove(keyFile(home, data)) }

func writeJSON(name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := privatefile.CreateTemp(name)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

func remove(name string) error {
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
