package cli

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/bonito-labs/drive/internal/server"
)

// Hosted sign-in is configured only on the server. A missing limit keeps
// registration closed, including when an operator first adds a provider.
func managedSignIn(env Env, public, domain string) (*server.ManagedConfig, error) {
	cfg := server.ManagedConfig{
		Issuer:       env.Getenv("BONITO_OIDC_ISSUER"),
		ClientID:     env.Getenv("BONITO_OIDC_CLIENT_ID"),
		ClientSecret: env.Getenv("BONITO_OIDC_CLIENT_SECRET"),
		Provider:     env.Getenv("BONITO_OIDC_PROVIDER"),
	}
	limit := env.Getenv("BONITO_MANAGED_MAX_ACCOUNTS")
	if cfg.Issuer == "" && cfg.ClientID == "" && cfg.ClientSecret == "" && cfg.Provider == "" && limit == "" {
		return nil, nil
	}
	if !hostedOrigin(public, domain) {
		return nil, Usagef("Managed sign-in requires --domain or a public HTTPS origin in --url.")
	}
	if limit != "" {
		n, err := strconv.Atoi(limit)
		if err != nil || n < 0 {
			return nil, Usagef("BONITO_MANAGED_MAX_ACCOUNTS must be zero or a positive integer.")
		}
		cfg.MaxAccounts = n
	}
	return &cfg, nil
}

func hostedOrigin(public, domain string) bool {
	if public == "" {
		return domain != "" && domain != server.NoDomain
	}
	u, err := url.Parse(public)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(public, "?#") || strings.HasSuffix(u.Host, ":") ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0 && strconv.FormatUint(n, 10) == port
	}
	return true
}

func mcpRedirects(env Env, public, domain string) ([]string, error) {
	raw := env.Getenv("BONITO_MCP_OAUTH_REDIRECTS")
	if raw == "" {
		return nil, nil
	}
	if !hostedOrigin(public, domain) {
		return nil, Usagef("MCP browser approval requires --domain or a public HTTPS origin in --url.")
	}
	callbacks := strings.Split(raw, ",")
	for i := range callbacks {
		callbacks[i] = strings.TrimSpace(callbacks[i])
	}
	return callbacks, nil
}
