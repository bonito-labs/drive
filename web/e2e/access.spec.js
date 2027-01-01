import { Client, dialog, drivesNav, expect, forgive, link, test } from "./helpers.js";

const content = (text) => ({ size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") });

async function chooseFolder(page, folder) {
  const box = dialog(page);
  await box.getByRole("combobox", { name: "Access to" }).selectOption("folder");
  await box.last().getByRole("button", { name: folder }).click();
  await box.last().getByRole("button", { name: "Use this folder" }).click();
  await expect(box.getByRole("combobox", { name: "Access to" })).toHaveValue("folder");
  await expect(box.locator(".agent-folder")).toContainText(`Only ${folder}`);
}

/** Connects an agent in the sandbox form, whose commands hold the address and the token. */
async function connect(page, { folder, write = true } = {}) {
  await page.getByRole("button", { name: "Connect an agent" }).click();
  const box = dialog(page);
  await box.getByRole("combobox", { name: "Agent" }).selectOption({ label: "A sandbox or script" });
  await expect(box.getByRole("combobox", { name: "Works for" })).toHaveValue("86400");
  if (folder) await chooseFolder(page, folder);
  await expect(box.getByRole("combobox", { name: "Permission" })).toHaveValue("write");
  if (!write) await box.getByRole("combobox", { name: "Permission" }).selectOption("read");
  await box.getByRole("button", { name: "Continue" }).click();
  const text = await box.getByRole("group", { name: "Command" }).innerText();
  await box.getByRole("button", { name: "Done" }).click();
  const url = text.match(/https?:\/\/[^\s'"]+/)[0];
  const token = text.match(/bon_[\w-]+/)[0];
  return new Client({ url, token });
}

test.describe("agents and devices", () => {
  let drive;
  test.beforeEach(async ({ page, client, signIn }) => {
    drive = await client.drive({ "shared/in.txt": "in", "private.txt": "no" });
    await signIn();
    await page.goto(drive.url("", "access"));
  });

  test("a connected agent works at the address shown, and Remove ends it at once", async ({ page }) => {
    const agent = await connect(page);
    await agent.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops: [{ kind: "put", path: "made.txt", content: content("by an agent") }] });
    expect(await drive.read("made.txt")).toBe("by an agent");
    await page.getByRole("button", { name: "Remove Sandbox or script" }).first().click();
    await dialog(page).getByRole("button", { name: "Remove", exact: true }).click();
    await expect(dialog(page)).toHaveCount(0);
    await expect(agent.send("GET", `${drive.base}/entries`)).rejects.toThrow(/401/);
  });

  test("the way to connect Claude Code says what to do next before what can go wrong", async ({ page }) => {
    await page.getByRole("button", { name: "Connect an agent" }).click();
    await dialog(page).getByRole("combobox", { name: "Agent" }).selectOption({ label: "Claude Code" });
    await dialog(page).getByRole("button", { name: "Continue" }).click();
    await expect(dialog(page)).toContainText(/Then start a new Claude Code session\. If Terminal says bonito already exists/);
    await dialog(page).getByText("Try a first edit").click();
    await expect(dialog(page).getByText(/Open Activity to review/)).toBeVisible();
  });

  test("the Bonito command can route writes to a fresh draft", async ({ page }) => {
    await page.evaluate(() => Object.defineProperty(navigator, "clipboard", { value: { writeText: async () => {} } }));
    await page.getByRole("button", { name: "Connect an agent" }).click();
    const box = dialog(page);
    await chooseFolder(page, "shared");
    await box.getByRole("button", { name: "Continue" }).click();
    await box.getByRole("button", { name: "Use the bonito command" }).click();
    const command = box.getByRole("group", { name: "Command" });
    const option = box.getByRole("checkbox", { name: "Start each MCP process in a new draft" });
    await expect(option).not.toBeChecked();
    await expect(command).toContainText("--auto-draft=false");
    const copy = box.getByRole("button", { name: "Copy the command" });
    await copy.click();
    await expect(copy).toHaveText("Copied");
    // Track keyboard focus through the command update. WebKit doesn't
    // necessarily focus a checkbox when it is clicked with a pointer.
    await option.focus();
    await option.press("Space");
    await expect(option).toBeChecked();
    await expect(copy).toHaveText("Copy");
    await expect(option).toBeFocused();
    await expect(command).toHaveText(/ --auto-draft$/);
    await box.getByText("Try a first edit").click();
    await expect(box.getByRole("group", { name: "First prompt" })).toContainText("shared/launch-test.md");
    await expect(box.getByRole("group", { name: "Handoff prompt" })).toContainText("shared/launch-test.md");
    await expect(box.getByRole("button", { name: "Copy the handoff prompt" })).toBeVisible();
    await expect(box).toContainText("Open Review inbox");
    await box.getByRole("button", { name: "Use direct setup" }).click();
    await expect(command).not.toContainText("--auto-draft");
    await expect(box).toContainText("Direct setup writes to the drive");
    await expect(box).toContainText("Open Activity");
  });

  test("one folder only", async ({ page }) => {
    const agent = await connect(page, { folder: "shared" });
    const { entries } = await agent.send("GET", `${drive.base}/entries?recursive=true`);
    expect(entries.map((entry) => entry.path)).toEqual(["shared", "shared/in.txt"]);
    await expect(agent.send("GET", `${drive.base}/files/private.txt`)).rejects.toThrow(/40[34]/);
    await expect(agent.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops: [{ kind: "put", path: "out.txt", content: content("x") }] })).rejects.toThrow(/40[34]/);
  });

  test("read only", async ({ page }) => {
    const agent = await connect(page, { write: false });
    expect(await agent.send("GET", `${drive.base}/files/private.txt`)).toBe("no");
    await expect(agent.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops: [{ kind: "put", path: "out.txt", content: content("x") }] })).rejects.toThrow(/403/);
    await expect(page.getByRole("list", { name: "Agents" })).toContainText("read only");
  });

  test("the dialog says when the agent has connected", async ({ page, client }) => {
    await page.getByRole("button", { name: "Connect an agent" }).click();
    await dialog(page).getByRole("button", { name: "Continue" }).click();
    const status = dialog(page).getByRole("status").filter({ hasText: "Claude Code" });
    await expect(status).toHaveText("Claude Code has not connected yet.");
    const secret = /Bearer (bon_[\w-]+)/.exec(await dialog(page).locator("pre, code").first().textContent())[1];
    await new Client({ url: client.url, token: secret }).send("GET", "/v1/drives");
    await expect(status).toHaveText("Claude Code is connected.");
  });

  test("the client, scope, permission and actions fit in a narrow window", async ({ page, client }) => {
    await page.setViewportSize({ width: 640, height: 568 });
    await page.getByRole("button", { name: "Connect an agent" }).click();
    const box = dialog(page);
    const provider = box.getByRole("combobox", { name: "Agent" });
    const lifetime = box.getByRole("combobox", { name: "Works for" });
    const proceed = box.getByRole("button", { name: "Continue" });
    await expect(provider).toHaveValue("claude");
    await expect(provider.locator("option")).toHaveText(["Claude Code", "Codex", "Cursor", "VS Code", "Gemini CLI", "Another agent", "A sandbox or script"]);
    await expect(box.getByRole("combobox", { name: "Access to" })).toHaveValue("drive");
    await expect(box.locator(".agent-drive")).toHaveText(drive.name);
    await expect(box.getByRole("combobox", { name: "Permission" })).toHaveValue("write");
    await expect(proceed).toBeInViewport({ ratio: 1 });
    await provider.selectOption("sandbox");
    await expect(lifetime).toHaveValue("86400");
    await expect(lifetime.locator("option")).toHaveText(["1 hour", "1 day", "7 days"]);
    await expect(proceed).toBeInViewport({ ratio: 1 });
    await box.getByRole("combobox", { name: "Permission" }).selectOption("read");
    await chooseFolder(page, "shared");
    await expect(proceed).toBeInViewport({ ratio: 1 });
    await provider.selectOption({ label: "Codex" });
    await expect(lifetime).toHaveCount(0);
    await expect(box.getByRole("combobox", { name: "Access to" })).toHaveValue("folder");
    await expect(box.locator(".agent-folder")).toContainText("Only shared");
    await expect(box.getByRole("combobox", { name: "Permission" })).toHaveValue("read");
    await expect(box.getByRole("button", { name: "Cancel" })).toBeInViewport({ ratio: 1 });
    await expect(proceed).toBeInViewport({ ratio: 1 });
    expect(await box.evaluate((el) => el.scrollWidth <= el.clientWidth && el.scrollHeight <= el.clientHeight)).toBe(true);
    await proceed.click();
    await expect(box.getByRole("heading", { name: "Put this in ~/.codex/config.toml" })).toBeVisible();
    await box.getByRole("button", { name: "Done" }).click();
    const { tokens } = await client.send("GET", "/v1/tokens");
    const created = tokens.find((token) => token.label === "Codex" && token.grants?.[0]?.drive === drive.id);
    expect(created).toMatchObject({ kind: "agent", grants: [{ drive: drive.id, folder: "shared", write: false }] });
    expect(created).not.toHaveProperty("expires");
  });

  test("the choices stay with the request and unlock after a failed connection", async ({ page, problems }) => {
    problems.allow(/status of 500 .*\/v1\/tokens$/);
    await page.getByRole("button", { name: "Connect an agent" }).click();
    const box = dialog(page);
    const provider = box.getByRole("combobox", { name: "Agent" });
    const lifetime = box.getByRole("combobox", { name: "Works for" });
    await provider.selectOption("sandbox");
    await lifetime.selectOption({ label: "1 hour" });
    const sent = Promise.withResolvers();
    await page.route("**/v1/tokens", (route) => route.request().method() === "POST" ? sent.resolve(route) : route.continue());
    await box.getByRole("button", { name: "Continue" }).click();
    const route = await sent.promise;
    const controls = [
      provider, lifetime, box.getByRole("combobox", { name: "Permission" }), box.getByRole("combobox", { name: "Access to" }),
    ];
    try {
      expect(route.request().postDataJSON()).toMatchObject({ kind: "sandbox", ttl: 3600e9, grants: [{ drive: drive.id, folder: "", write: true }] });
      for (const control of controls) await expect(control).toBeDisabled();
    } finally {
      await route.fulfill({ status: 500, json: { error: { code: "internal", message: "Try again." } } });
    }
    await expect(box.getByRole("alert")).toHaveText("Try again.");
    for (const control of controls) await expect(control).toBeEnabled();
    await expect(lifetime).toHaveValue("3600");
  });

  test("signs in another browser", async ({ page, browser }) => {
    await page.getByRole("button", { name: "Sign in another browser" }).click();
    await expect(dialog(page)).toContainText(/This single-use link signs the other browser in as you\. It expires in /);
    const url = await dialog(page).getByRole("group", { name: "Sign-in link" }).innerText();
    const context = await browser.newContext();
    const other = await context.newPage();
    await other.goto(url);
    await expect(drivesNav(other)).toBeVisible();
    await other.goto(drive.url());
    await expect(link(other, "private.txt")).toBeVisible();
    await context.close();
  });

  test("lets a computer in with the right code only", async ({ page, client, problems }) => {
    problems.allow(/status of 40\d/);
    const response = await fetch(`${client.url}/v1/device`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ label: "bonito on attic" }) });
    const started = await response.json();
    await page.goto(`${client.url}/device`);
    const code = page.getByLabel("The code its terminal shows");
    await code.fill("ZZZZ-ZZZZ");
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page.getByRole("heading", { name: "No computer to let in" })).toBeVisible();
    await page.getByRole("button", { name: "Type the code again" }).click();
    await code.fill(started.user_code.toLowerCase());
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page.getByText("bonito on attic")).toBeVisible();
    await page.getByRole("button", { name: "Let it in" }).click();
    await expect(page.getByRole("heading", { name: "The computer is in" })).toBeVisible();
  });
});

test("a viewer cannot grant editing access to an agent", async ({ page, server, problems }) => {
  await page.goto(server.viewer_signin);
  await page.getByRole("link", { name: "Agents and devices" }).click();
  await page.setViewportSize({ width: 640, height: 568 });
  await page.getByRole("button", { name: "Connect an agent" }).click();
  const box = dialog(page);
  await expect(box.getByRole("combobox", { name: "Permission" })).toHaveValue("read");
  await expect(box.getByRole("option", { name: "Can edit" })).toBeDisabled();
  await expect(box).toContainText("You can only read this drive.");
  await box.getByRole("combobox", { name: "Agent" }).selectOption("sandbox");
  await expect(box.getByRole("option", { name: "Can edit" })).toBeDisabled();
  await expect(box.getByRole("button", { name: "Continue" })).toBeInViewport({ ratio: 1 });
  await box.getByRole("button", { name: "Cancel" }).click();
  forgive(problems);
});
