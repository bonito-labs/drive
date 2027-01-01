import { dialog, drivesNav, expect, test } from "./helpers.js";

test.use({ seed: "setup", ignoreHTTPSErrors: true });

test.beforeEach(async ({ page, problems }) => {
  problems.allow(/status of 401 .*\/v1\/(me|drives)$/);
  await page.route("**/v1/setup", (route) => route.fulfill({ json: { available: false } }));
  await page.route("**/signin/managed", (route) => route.fulfill({
    json: { available: true, signup: true, provider: "Work ID" },
  }));
});

// Use a fresh HTTPS server's first-owner flow to create a real session cookie
// while simulating the round trip through a provider.
async function throughProvider(page, server, asked) {
  const provider = "https://identity.example.invalid/authorize";
  await page.route("**/signin/managed/start", (route) => {
    expect(route.request().method()).toBe("POST");
    expect(route.request().headers()["bonito-console"]).toBe("1");
    return route.fulfill({ json: { url: provider } });
  });
  await page.route(provider, async (route) => {
    const session = await page.context().request.post(server.url + "/v1/setup", {
      headers: { Origin: server.url, "Bonito-Console": "1" }, data: { code: server.setup_code },
    });
    await expect(session).toBeOK();
    await route.fulfill({
      contentType: "text/html",
      body: `<a href="${server.url}/?signed_in=managed">Return to Bonito</a>`,
    });
  });
  await page.goto(asked);
  const signIn = page.getByRole("button", { name: "Continue with Work ID" });
  await expect(signIn).toHaveAccessibleDescription(/first sign-in creates a drive/);
  await signIn.press("Enter");
  await expect(page).toHaveURL(provider);
  await page.getByRole("link", { name: "Return to Bonito" }).click();
}

test("a provider sign-in returns to the requested page after a confirmed session", async ({ page, viewerServer: server }) => {
  const asked = `${server.url}/activity/${server.drive}`;
  await throughProvider(page, server, asked);
  await expect(drivesNav(page)).toBeVisible();
  await expect(page).toHaveURL(asked);
  expect(await page.evaluate(() => sessionStorage.getItem("bonito.asked"))).toBeNull();
});

test("a provider sign-in resumes an agent approval without granting access", async ({ page, viewerServer: server }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  const ticket = "managed-agent-request_example-0123456789";
  const requests = [];
  await page.route("**/oauth/**", (route) => {
    const request = route.request();
    requests.push([request.method(), new URL(request.url()).searchParams.get("ticket")]);
    return route.fulfill({ json: {
      client: "Codex", redirect_uri: "https://client.example.com/completed", write: true,
      expires: new Date(Date.now() + 180000).toISOString(),
    } });
  });
  await throughProvider(page, server, `${server.url}/agent-access#${ticket}`);
  await expect(page.getByRole("heading", { name: "Connect an agent?" })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "Drive" })).toHaveValue(server.drive);
  await expect(page.getByRole("combobox", { name: "Access" })).toHaveValue("read");
  await expect(page.getByRole("button", { name: "Allow read access" })).toBeEnabled();
  await expect(page.getByRole("button", { name: "Decline" })).toBeEnabled();
  expect(requests).toEqual([["GET", ticket]]);
  expect(await page.evaluate(() => sessionStorage.getItem("bonito.asked"))).toBeNull();
  expect(await page.locator(".door").evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
});

test("copying an advertised MCP URL creates no token and preserves the scoped setup", async ({ page, viewerServer: server }) => {
  const url = server.url + "/mcp";
  const tokens = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && request.url() === server.url + "/v1/tokens") tokens.push(request.postDataJSON());
  });
  await page.route("**/.well-known/oauth-protected-resource/mcp", (route) => route.fulfill({ json: {
    resource: url, authorization_servers: [server.url], scopes_supported: ["drive:read", "drive:write"],
  } }));
  await throughProvider(page, server, `${server.url}/access/${server.drive}`);
  await page.evaluate(() => Object.defineProperty(navigator, "clipboard", {
    value: { writeText: async (text) => { window.copied = text; } },
  }));
  await page.getByRole("button", { name: "Connect an agent" }).click();
  const box = dialog(page);
  const agent = box.getByRole("combobox", { name: "Agent" });
  const permission = box.getByRole("combobox", { name: "Permission" });
  const byURL = box.getByRole("button", { name: "Use MCP URL" });
  await expect(byURL).toBeVisible();
  await agent.selectOption("sandbox");
  await expect(byURL).toHaveCount(0);
  await agent.selectOption("codex");
  await permission.selectOption("read");
  await page.setViewportSize({ width: 320, height: 640 });
  await expect(byURL).toBeInViewport({ ratio: 1 });
  await byURL.press("Enter");
  await expect(box.getByRole("group", { name: "MCP URL" })).toHaveText(url);
  await expect(box).toContainText("approved by this server");
  await expect(box).toContainText("Leave the API key blank");
  await expect(box).toContainText("24 hours");
  await expect(box).toContainText("Agents and devices");
  const copy = box.getByRole("button", { name: "Copy the mcp url" });
  await expect(copy).toBeFocused();
  await copy.click();
  await expect(copy).toHaveText("Copied");
  expect(await page.evaluate(() => window.copied)).toBe(url);
  expect(tokens).toEqual([]);
  await box.getByRole("button", { name: "Use a token instead" }).click();
  await expect(byURL).toBeFocused();
  await expect(agent).toHaveValue("codex");
  await expect(permission).toHaveValue("read");
  await box.getByRole("button", { name: "Continue" }).click();
  await expect(box.getByRole("group", { name: "Settings" })).toContainText("Authorization");
  expect(tokens).toHaveLength(1);
  expect(tokens[0].grants).toMatchObject([{ drive: server.drive, write: false }]);
});

test("a cancelled sign-in on a phone leaves the other sign-in methods available", async ({ page, server }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await page.goto(server.url + "/?signin_error=cancelled");
  await expect(page.getByRole("alert")).toContainText("Sign-in was cancelled");
  await expect(page).toHaveURL(server.url + "/");
  await expect(page.getByRole("button", { name: "Continue with Work ID" })).toBeVisible();
  expect(await page.locator(".door").evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
  await page.getByRole("button", { name: "Use a token instead" }).click();
  await expect(page.getByLabel("Token", { exact: true })).toBeFocused();
  await page.reload();
  await expect(page.getByRole("button", { name: "Continue with Work ID" })).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);
});
