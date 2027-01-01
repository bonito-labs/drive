# Sign in to a personal drive and connect an agent

**Available on [`main`](../README.md#build-from-source) after v0.2.0.** These two options are off by default. Use either or both on a Bonito server you operate. You supply the HTTPS address, persistent storage and [backups](hosting.md#backups).

## What the user does

1. Open the server in a browser and choose **Continue with Work ID**. The operator chooses the name on the button. The first successful sign-in creates a private drive called **Drive**. Use the same provider account on another computer to get back to it.
2. In **Connect an agent**, choose **Use MCP URL** and paste the URL into an approved remote MCP client. Choose OAuth and leave the API key blank. Starting in the client also works. Signing in brings you back to its request.
3. Check **Signed in as** and the full **Return to** address. Decline if you did not start the connection or do not recognize the destination. Choose one drive and optionally enter an existing folder such as `projects/launch`. Leaving the folder empty shares the whole drive.
4. Choose **Allow read access**. If the client requested edits and you can write to the drive, you can change **Access** to **Can edit**. This also allows deletion. The grant covers current and future files within the selected location.
5. Revoke a connection in **Agents and devices**. Signing out of the browser leaves issued agent connections in place. Each connection expires after 24 hours. Reconnect to approve another day.

If the URL option is missing or a client cannot register, use the existing token setup in **Connect an agent**. Local servers and existing tokens continue to work.

## Prepare the server

Use a source build, one running server process and a stable HTTPS origin such as `https://drive.example.com`. Serve at the root of the domain. Use `bonito serve --domain drive.example.com` for direct HTTPS. With an existing HTTPS proxy, keep the plain HTTP listener private, preserve the public `Host` and pass all paths through, including `/.well-known/`. For example, on the same host as the proxy, run

```sh
bonito serve --listen 127.0.0.1:7420 --behind-proxy --url https://drive.example.com
```

On a new server, put a random 32–256 character `BONITO_SETUP_CODE` in the host's secret settings **before the first start**. Open the public URL, enter **Setup code**, choose **Claim drive** and wait for Files to open. Keep an independent owner sign-in for recovery. A provider account always starts as a regular user. Setting a new code cannot reclaim an existing server.

Back up existing data before updating. Keep production secrets outside the repository and out of command lines. Avoid logging callback query strings, cookies or authorization headers.

## Enable personal drives

Register a confidential web application with your OpenID Connect provider. Restrict it to the people you intend to enroll. Enable the authorization code flow with S256 PKCE, the `openid profile` scopes and the exact return URL `https://drive.example.com/signin/managed/callback`. Substitute your public origin throughout. The provider must support discovery, HTTPS endpoints and signed ID tokens.

Set these environment variables on the server and restart it.

| Variable | Value |
| --- | --- |
| `BONITO_OIDC_ISSUER` | Exact HTTPS issuer, including any tenant path. Use the issuer itself, without the discovery document suffix. |
| `BONITO_OIDC_CLIENT_ID` | The provider's application ID. |
| `BONITO_OIDC_CLIENT_SECRET` | The private application secret from the provider. |
| `BONITO_OIDC_PROVIDER` | Optional sign-in button label such as `Work ID`. Defaults to `your organization`. |
| `BONITO_MANAGED_MAX_ACCOUNTS` | Start with a small positive number such as `5`. Zero or an omitted limit lets only previously enrolled users sign in. |

The limit counts current provider accounts. It does not cap storage, drives or invitations. Restrict access at the provider and monitor the disk. Other users start without access to the new drive. The server operator controls the underlying data.

Bonito matches the exact issuer and subject. An identical name or email never links a provider account to a local account. Changing issuer or subject may create a new account. Closing registration leaves existing sign-ins working. Disabling a person at the provider alone does not revoke Bonito sessions or tokens. Removing the person in Bonito revokes access, transfers drives they alone owned to the removing administrator and prevents that same identity from enrolling again. Back up before removing someone.

## Enable agent approval

Set `BONITO_MCP_OAUTH_REDIRECTS` to a comma-separated list of return addresses from clients you trust. Restart the server. This setting works with existing Bonito logins, even without a provider.

- For a web client, register its exact HTTPS callback, including the path and any final slash. For example, `https://client.example.org/oauth/return`.
- For a desktop client, `http://127.0.0.1/callback` allows a dynamically chosen port on that exact address and path. Use `http://[::1]/callback` for IPv6. Include a specific port to fix it. The client must send a port. The name `localhost` is unsupported.
- Use plain paths without a query, fragment, percent escapes or wildcards. Never add a callback simply because someone sent a link. The destination identifies where the code goes. It does not prove which desktop app is listening.

The client needs dynamic registration with one return address, public client authentication (`none`), the authorization code flow and S256 PKCE. Send the exact `resource=https://drive.example.com/mcp` at authorization and token exchange. The scopes are `drive:read` and `drive:write`. Access tokens work only at that MCP resource. There is no refresh token. Removing a callback stops new approvals for it. Revoke any existing connections in **Agents and devices** too.

## Deploy with Docker Compose

The [override](../packaging/managed/compose.yaml) keeps the [base configuration](../packaging/compose.yaml), its `/data` volume and its listener on `127.0.0.1:7420`. Set up the HTTPS proxy first. In a private environment file outside the checkout, such as `/etc/bonito/server.env`, set `BONITO_PUBLIC_URL=https://drive.example.com` and the variables for the options you need. Supply a setup code for a new server. Leave the provider variables and the account limit unset for agent approval alone.

From the repository root, [validate the configuration](https://docs.docker.com/reference/cli/docker/compose/config/) without printing interpolated secrets, then start the service.

```sh
docker compose --env-file /etc/bonito/server.env -f packaging/compose.yaml -f packaging/managed/compose.yaml config --quiet
docker compose --env-file /etc/bonito/server.env -f packaging/compose.yaml -f packaging/managed/compose.yaml up -d --build
```

Use the same project name and volume when updating an existing server. On [Render](../packaging/render/README.md), use the service environment settings and its generated HTTPS address instead. The Blueprint already sets the public URL and generates the setup code.

## Check the setup

After the owner has opened Files, check the endpoints for the options you enabled.

```sh
curl -fsS https://drive.example.com/signin/managed
curl -fsS https://drive.example.com/.well-known/oauth-protected-resource/mcp
```

The first should report `available: true` and the provider label. The second should return JSON with the exact public MCP URL. These checks confirm the advertised settings. Complete a sign-in in a private window, create a test file and reopen it from another browser. Approve a read-only connection, verify the client can see the file and revoke the connection.

If the button is missing, check owner setup, HTTPS and the proxy's host header. If sign-in fails, compare the registered callback and issuer with the configured values. Confirm the provider accepts the client and registration is open for first-time users. Sign-in and approval requests expire after ten minutes and are lost on restart. Start again in the same tab. The client has one minute to redeem an approved code.
