import { Client, Drive, dialog, drivesNav, expect, forgive, link, test } from "./helpers.js";

test.use({ seed: "empty", screenshot: "off", trace: "off" });

const button = (page, name) => page.getByRole("button", { name, exact: true });
const welcome = (page) => page.getByRole("heading", { name: /Meet Bonito Drive/ });
const next = (page) => button(page, "Next").click();

async function firstDrive(server) {
  const client = new Client(server);
  const { drives: [{ id, name }] } = await client.send("GET", "/v1/drives");
  return new Drive(client, id, name);
}

async function begin(page, server, problems) {
  await page.goto(server.signin);
  await expect(welcome(page)).toBeVisible();
  await expect(drivesNav(page)).toHaveCount(0);
  await expect(button(page, "New")).toHaveCount(0);
  forgive(problems);
}

test("a first visit explains the drive before setup and can be skipped or replayed", async ({ page, viewerServer: server, problems }) => {
  const drive = await firstDrive(server);
  const writes = [];
  page.on("request", (req) => {
    if (req.method() === "POST" && /\/(tokens|commits)$/.test(req.url())) writes.push(req.url());
  });
  await begin(page, server, problems);
  await expect(welcome(page)).toBeFocused();
  await expect(page.getByText(/A shared drive for you/)).toBeVisible();
  await expect(button(page, "Claude Code")).toHaveCount(0);
  await page.keyboard.press("ArrowRight");
  await expect(page.getByRole("heading", { name: /Pick up where you left off/ })).toBeFocused();
  await page.keyboard.press("ArrowLeft");
  await expect(welcome(page)).toBeFocused();
  await button(page, "Skip to Files").press("Enter");
  await expect(drivesNav(page)).toBeVisible();
  await expect(page.locator("section.folder")).toBeFocused();
  await page.reload();
  await expect(drivesNav(page)).toBeVisible();
  await expect(welcome(page)).toHaveCount(0);
  await button(page, "View options").click();
  await page.getByRole("menuitem", { name: "Welcome to Bonito Drive…" }).click();
  await expect(welcome(page)).toBeVisible();
  await next(page);
  await button(page, "Back").click();
  await expect(welcome(page)).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(drive.url());
  await expect(drivesNav(page)).toBeVisible();
  expect(await drive.paths()).toEqual([]);
  expect(writes).toEqual([]);
});

test("a choice prepares the right client without granting access or creating files", async ({ page, viewerServer: server, problems }) => {
  const drive = await firstDrive(server);
  const grants = [];
  page.on("request", (req) => {
    if (req.method() === "POST" && req.url().endsWith("/v1/tokens")) grants.push(req.url());
  });
  await begin(page, server, problems);
  await next(page);
  await next(page);
  const box = dialog(page);
  for (const [name, value] of [["Claude Code", "claude"], ["Codex", "codex"], ["Cursor", "cursor"]]) {
    await button(page, name).click();
    await expect(box.getByRole("combobox", { name: "Agent" })).toHaveValue(value);
    await expect(box.getByRole("combobox", { name: "Permission" })).toBeEnabled();
    await page.keyboard.press("Escape");
    await expect(box).toHaveCount(0);
    await expect(button(page, name)).toBeVisible();
  }
  await button(page, "More agents").click();
  await page.getByRole("menuitem", { name: "Gemini CLI" }).click();
  await expect(box.getByRole("combobox", { name: "Agent" })).toHaveValue("gemini");
  await button(box, "Cancel").click();
  await button(page, "Back").click();
  await expect(page.getByText(/Open the same file/)).toBeVisible();
  await next(page);
  await button(page, "Open Files").click();
  await expect(drivesNav(page)).toBeVisible();
  expect(grants).toEqual([]);
  expect(await drive.paths()).toEqual([]);
});

test("a narrow screen fits all three steps with storage blocked and reduced motion", async ({ page, viewerServer: server, problems }) => {
  await page.addInitScript(() => {
    Object.defineProperty(window, "localStorage", { get() { throw new Error("Storage disabled"); } });
  });
  await page.setViewportSize({ width: 320, height: 568 });
  await page.emulateMedia({ reducedMotion: "reduce" });
  await begin(page, server, problems);
  for (let i = 0; i < 3; i++) {
    const main = page.getByRole("main");
    expect(await main.evaluate((el) => el.clientWidth === innerWidth && el.clientHeight === innerHeight &&
      el.scrollWidth <= innerWidth && el.scrollHeight <= innerHeight && !el.getAnimations({ subtree: true }).length)).toBe(true);
    await expect(button(page, i === 2 ? "Open Files" : "Next")).toBeInViewport({ ratio: 1 });
    if (i < 2) await next(page);
  }
  await button(page, "Codex").click();
  await expect(button(dialog(page), "Continue")).toBeInViewport({ ratio: 1 });
  await button(dialog(page), "Cancel").click();
  await button(page, "Open Files").click();
  await expect(drivesNav(page)).toBeVisible();
});

test("an existing drive can replay the welcome without changing its files", async ({ page, viewerServer: server, problems }) => {
  const drive = await firstDrive(server);
  await drive.write("my-note.md", "My own work");
  await page.goto(server.signin);
  await expect(link(page, "my-note.md")).toBeVisible();
  await expect(welcome(page)).toHaveCount(0);
  forgive(problems);
  await button(page, "View options").click();
  await page.getByRole("menuitem", { name: "Welcome to Bonito Drive…" }).click();
  await expect(welcome(page)).toBeVisible();
  await next(page);
  await button(page, "Skip to Files").click();
  await expect(link(page, "my-note.md")).toBeVisible();
  expect(await drive.paths()).toEqual(["my-note.md"]);
  expect(await drive.read("my-note.md")).toBe("My own work");
});

test("a returning owner with an agent goes straight to an empty drive", async ({ page, viewerServer: server, problems }) => {
  const drive = await firstDrive(server);
  await drive.client.send("POST", "/v1/tokens", {
    label: "Existing agent", kind: "agent", grants: [{ drive: drive.id, write: false }],
  });
  await page.goto(server.signin);
  await expect(drivesNav(page)).toBeVisible();
  await expect(welcome(page)).toHaveCount(0);
  forgive(problems);
});

test("a stalled connection check cannot block Files", async ({ page, viewerServer: server, problems }) => {
  const held = Promise.withResolvers();
  let requested = false;
  await page.route("**/v1/tokens", async (route) => {
    requested = true;
    await held.promise;
    await route.fulfill({ json: { tokens: [] } });
  });
  try {
    await page.goto(server.signin);
    await expect(drivesNav(page)).toBeVisible({ timeout: 8000 });
    expect(requested).toBe(true);
    await expect(welcome(page)).toHaveCount(0);
    forgive(problems);
  } finally {
    held.resolve();
  }
});

test("replaying setup preserves read-only folder selection", async ({ page, viewerServer: server, problems }) => {
  const drive = await firstDrive(server);
  await drive.write("Notes/first.md", "Project notes");
  await page.goto(server.signin);
  await expect(link(page, "Notes")).toBeVisible();
  forgive(problems);
  await button(page, "View options").click();
  await page.getByRole("menuitem", { name: "Welcome to Bonito Drive…" }).click();
  await next(page);
  await next(page);
  await button(page, "Codex").click();
  const box = dialog(page);
  await box.getByRole("combobox", { name: "Permission" }).selectOption("read");
  await box.getByRole("combobox", { name: "Access to" }).selectOption("folder");
  await button(box.last(), "Notes").click();
  await button(box.last(), "Use this folder").click();
  await expect(box).toContainText("Only Notes");
  const created = page.waitForRequest((req) => req.method() === "POST" && req.url().endsWith("/v1/tokens"));
  await button(box, "Continue").click();
  expect((await created).postDataJSON()).toMatchObject({
    kind: "agent", label: "Codex", grants: [{ drive: drive.id, folder: "Notes", write: false }],
  });
  await button(box, "Done").click();
  await expect(page).toHaveURL(drive.url());
  await expect(link(page, "Notes")).toBeVisible();
  expect(await drive.paths()).toEqual(["Notes/", "Notes/first.md"]);
});

test("invited viewers go straight to Files even with a welcome link", async ({ page, viewerServer: server, problems }) => {
  const drive = await firstDrive(server);
  await page.goto(server.viewer_signin);
  await expect(drivesNav(page)).toBeVisible();
  forgive(problems);
  await page.goto(drive.url() + "?welcome=1");
  await expect(page.getByText("This drive is empty")).toBeVisible();
  await expect(welcome(page)).toHaveCount(0);
  await button(page, "View options").click();
  await expect(page.getByRole("menuitem", { name: "Welcome to Bonito Drive…" })).toHaveCount(0);
});
