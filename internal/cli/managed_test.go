package cli

import (
	"strings"
	"testing"
)

func TestManagedSignInOptions(t *testing.T) {
	const origin = "https://drive.example.org"
	vars := map[string]string{}
	env := Env{Getenv: func(k string) string { return vars[k] }}
	if c, err := managedSignIn(env, "", ""); err != nil || c != nil {
		t.Fatalf("ordinary startup: %v", err)
	}
	if urls, err := mcpRedirects(env, "", ""); err != nil || len(urls) > 0 {
		t.Fatal(urls, err)
	}

	vars["BONITO_OIDC_ISSUER"] = "https://login.example.org/tenant"
	vars["BONITO_OIDC_CLIENT_ID"] = "bonito"
	vars["BONITO_OIDC_CLIENT_SECRET"] = "test-provider-value"
	vars["BONITO_OIDC_PROVIDER"] = "Work ID"
	vars["BONITO_MCP_OAUTH_REDIRECTS"] = "http://127.0.0.1/callback, https://client.example.org/return"
	cfg, err := managedSignIn(env, origin, "")
	if err != nil || cfg == nil || cfg.MaxAccounts != 0 || cfg.Provider != "Work ID" ||
		cfg.Issuer != vars["BONITO_OIDC_ISSUER"] || cfg.ClientID != "bonito" || cfg.ClientSecret != vars["BONITO_OIDC_CLIENT_SECRET"] {
		t.Fatalf("unexpected managed configuration: %v", err)
	}
	if hostedOrigin("", "none") || !hostedOrigin(origin+":8443/", "none") {
		t.Fatal("--domain none should disable direct HTTPS and leave the proxy URL available")
	}
	for _, bad := range []string{
		"", "http://drive.example.org", "https://bob@drive.example.org", origin + "/subdir", origin + "?x",
		origin + "/#x", origin + "#", origin + ":", origin + ":0", origin + ":65536", origin + ":0443",
	} {
		if _, err := managedSignIn(env, bad, ""); err == nil {
			t.Errorf("managed sign-in allowed for %q", bad)
		}
		if _, err := mcpRedirects(env, bad, ""); err == nil {
			t.Errorf("MCP callback allowed for %q", bad)
		}
	}
	for _, bad := range []string{"-1", "many", "1.5"} {
		vars["BONITO_MANAGED_MAX_ACCOUNTS"] = bad
		if _, err := managedSignIn(env, origin, ""); err == nil {
			t.Errorf("accepted limit %q", bad)
		}
	}
	vars["BONITO_MANAGED_MAX_ACCOUNTS"] = "12"
	if cfg, err := managedSignIn(env, "", "drive.example.org"); err != nil || cfg.MaxAccounts != 12 {
		t.Fatalf("account limit: %v", err)
	}
	redirects, err := mcpRedirects(env, origin, "")
	if err != nil || len(redirects) != 2 || redirects[1] != "https://client.example.org/return" {
		t.Fatal(redirects, err)
	}
	t.Setenv("BONITO_OIDC_CLIENT_SECRET", "only-for-serve")
	for _, bucket := range []bool{false, true} {
		for _, pair := range childEnv(bucket) {
			name, _, _ := strings.Cut(pair, "=")
			if strings.EqualFold(name, "BONITO_OIDC_CLIENT_SECRET") {
				t.Fatalf("child received the provider secret, bucket=%t", bucket)
			}
		}
	}
}
