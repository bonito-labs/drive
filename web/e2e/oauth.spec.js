import { createHash, randomBytes } from "node:crypto";
import { expect, test } from "./helpers.js";

test.use({ seed: "setup", ignoreHTTPSErrors: true });

// The callback stands in for a desktop application. Discovery, registration,
// the consent page, token exchange and tool calls all use the real server.
test("approve one MCP connection in a browser and use it without a session cookie", async ({
  page, request, viewerServer: server, problems,
}) => {
  problems.allow(/status of 401 .*\/v1\/(me|drives)$/);
  const resource = server.url + "/mcp";
  const redirect = "http://127.0.0.1:34567/callback";
  const challenge = await request.post(resource, { data: {} });
  expect(challenge.status()).toBe(401);
  const metadata = server.url + "/.well-known/oauth-protected-resource/mcp";
  expect(challenge.headers()["www-authenticate"]).toContain(`resource_metadata="${metadata}"`);
  const protectedResource = await (await request.get(metadata)).json();
  expect(protectedResource.resource).toBe(resource);
  const issuer = protectedResource.authorization_servers[0];
  const oauth = await (await request.get(issuer + "/.well-known/oauth-authorization-server")).json();
  const registration = await request.post(oauth.registration_endpoint, {
    data: { redirect_uris: [redirect], token_endpoint_auth_method: "none" },
  });
  expect(registration.status()).toBe(201);
  const { client_id } = await registration.json();
  const verifier = randomBytes(32).toString("base64url");
  const state = randomBytes(16).toString("base64url");
  const query = new URLSearchParams({
    response_type: "code", client_id, redirect_uri: redirect, resource, state,
    code_challenge_method: "S256", code_challenge: createHash("sha256").update(verifier).digest("base64url"),
    scope: "drive:read drive:write",
  });
  await page.goto(server.url);
  await page.getByLabel("Setup code", { exact: true }).fill(server.setup_code);
  await page.getByRole("button", { name: "Claim drive" }).click();
  await expect(page).toHaveURL(server.url + "/files/" + server.drive);

  await page.route(redirect + "?*", (route) => route.fulfill({ contentType: "text/plain", body: "Back in the agent" }));
  await page.goto(oauth.authorization_endpoint + "?" + query);
  await expect(page.getByText(redirect, { exact: true })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "Access" })).toHaveValue("read");
  await page.getByRole("button", { name: "Allow read access" }).click();
  await expect(page.getByText("Back in the agent")).toBeVisible();
  const returned = new URL(page.url()).searchParams;
  expect(returned.get("state")).toBe(state);
  const form = {
    grant_type: "authorization_code", code: returned.get("code"), client_id,
    redirect_uri: redirect, resource, code_verifier: verifier,
  };
  const response = await request.post(oauth.token_endpoint, { form });
  expect(response.status()).toBe(200);
  const { scope, access_token } = await response.json();
  expect(scope).toBe("drive:read");
  expect((await request.post(oauth.token_endpoint, { form })).status()).toBe(400);
  const reply = await request.post(resource, {
    headers: { Authorization: "Bearer " + access_token, Accept: "application/json, text/event-stream" },
    data: { jsonrpc: "2.0", id: 1, method: "tools/list", params: {} },
  });
  expect(reply.status()).toBe(200);
  const tools = (await reply.json()).result.tools.map(({ name }) => name);
  expect(tools).toContain("list");
  expect(tools).not.toContain("write");
});
