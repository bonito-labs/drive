import { expect, forgive, test } from "./helpers.js";

const button = (page) => page.getByRole("button", { name: /^You are / });
const menu = (page) => page.getByRole("menu", { name: "Account" });
const choose = async (page, name) => {
  await menu(page).getByRole("menuitem", { name: "Settings…" }).click();
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name }).click();
};

test("the account opens on Settings and keeps sign out last", async ({ page, signIn }) => {
  await signIn();
  await expect(button(page)).toHaveText("Ana Ruiz");
  await expect(button(page).locator("svg.mark")).toBeVisible();
  await button(page).press("Enter");
  await expect(menu(page)).toBeVisible();
  await expect(menu(page).locator("svg.mark")).toBeVisible();
  await expect(button(page)).toHaveAttribute("aria-expanded", "true");
  await expect(menu(page)).toContainText("Ana Ruiz");
  await expect(menu(page).getByRole("menuitem", { name: "Settings…" })).toBeFocused();
  await page.keyboard.press("End");
  await expect(menu(page).getByRole("menuitem", { name: "Sign out" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(button(page)).toBeFocused();
  await expect(button(page)).toHaveAttribute("aria-expanded", "false");
  await button(page).click();
  await choose(page, "Agents and devices");
  await expect(page.getByRole("main")).toContainText("Devices");
  await expect(menu(page)).toHaveCount(0);
});

test("choose which drive opens here without redirecting links to other drives", async ({ page, client, signIn, server }) => {
  const first = await client.drive();
  const other = await client.drive({ "Notes/": "" });
  await signIn();
  await page.goto(other.url());
  await button(page).click();
  await choose(page, /My drives/);
  const list = page.getByRole("main", { name: "My drives" });
  await list.getByLabel("Open at startup").selectOption({ label: first.name });
  await list.getByRole("button", { name: "Done" }).click();
  await expect(page).toHaveURL(other.url());
  await page.goto(server.url);
  await expect(page).toHaveURL(first.url());
  await page.goto(other.url("Notes"));
  await expect(button(page)).toBeVisible();
  await expect(page).toHaveURL(other.url("Notes"));
  await button(page).click();
  await choose(page, /My drives/);
  await list.getByRole("link", { name: first.name }).click();
  await expect(list).toHaveCount(0);
  await expect(page).toHaveURL(other.url("Notes"));
  await page.getByRole("link", { name: "Open drive" }).click();
  await expect(page).toHaveURL(first.url());
  await page.goto(other.url());
  await expect(button(page)).toBeVisible();
  await client.send("DELETE", first.base);
  await page.goto(server.url);
  await expect(button(page)).toBeVisible();
  await expect(page).toHaveURL(other.url());
});

test("the account menu opens Settings from the sidebar in a short window", async ({ page, signIn }) => {
  await page.setViewportSize({ width: 640, height: 400 });
  await signIn();
  await button(page).click();
  await expect(menu(page)).toBeInViewport({ ratio: 1 });
  await choose(page, /My profile/);
  const profile = page.getByRole("main", { name: "My profile" });
  await expect(profile).toBeVisible();
  await expect(profile.locator("svg.mark")).toBeVisible();
  await expect(profile).toContainText(new URL(page.url()).host);
  await page.keyboard.press("Escape");
  await expect(profile).toHaveCount(0);
  await button(page).click();
  await choose(page, "Agents and devices");
  await expect(page.getByRole("navigation", { name: "Settings" })).toBeVisible();
  await expect(page.getByRole("main")).toContainText("Devices");
});

test("change a display name without leaving the current file or rewriting earlier authors", async ({ page, signIn, client, problems }) => {
  const { user } = await client.send("GET", "/v1/me");
  const drive = await client.drive({ "note.txt": "one" });
  const edit = async () => {
    await button(page).click();
    await choose(page, /My profile/);
  };
  const profile = page.getByRole("main", { name: "My profile" });
  const save = profile.getByRole("button", { name: "Save" });
  const field = profile.getByLabel("Display name");
  const before = await drive.stat("note.txt");
  await signIn();
  await page.goto(drive.url("note.txt"));
  await edit();
  await field.fill("   ");
  await save.click();
  await expect(profile.getByRole("alert")).toContainText("Enter a display name");
  problems.allow(/status of 409/);
  await field.fill("Tom Becker");
  await save.click();
  await expect(profile.getByRole("alert")).toContainText("already called");
  try {
    await field.fill("  Ana López  ");
    await save.click();
    await expect(profile).toHaveCount(0);
    await expect(button(page)).toHaveAccessibleName("You are Ana López");
    await expect(button(page)).toHaveText("Ana López");
    await expect(button(page).locator("svg.mark")).toBeVisible();
    await expect(page).toHaveURL(drive.url("note.txt"));
    await page.reload();
    await expect(button(page)).toHaveAccessibleName("You are Ana López");
    expect((await client.send("GET", "/v1/me")).user).toEqual({ ...user, name: "Ana López" });
    expect((await drive.stat("note.txt")).actor).toEqual(before.actor);
    await drive.write("note.txt", "two");
    expect((await drive.stat("note.txt")).actor.name).toBe("Ana López");
  } finally {
    const current = (await client.send("GET", "/v1/me")).user;
    if (current.name !== user.name) await client.send("PATCH", "/v1/me", { user: user.id, previous: current.name, name: user.name });
  }
});

test("a cancelled or failed sign out leaves unsaved text available", async ({ page, signIn, client, problems }) => {
  const drive = await client.drive({ "plan.md": "First" });
  await signIn();
  await page.goto(drive.url("plan.md"));
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const box = page.getByRole("textbox", { name: "Text of plan.md" });
  await box.fill("Keep this draft");
  const drafts = () => page.evaluate(() => Object.keys(localStorage).filter((key) => key.startsWith("bonito.draft:")).map((key) => JSON.parse(localStorage[key]).text));
  await expect.poll(drafts).toContain("Keep this draft");
  const ask = page.getByRole("dialog", { name: "Sign out and discard unsaved changes?" });
  const signOut = async () => {
    await button(page).click();
    await menu(page).getByRole("menuitem", { name: "Sign out" }).click();
    await expect(ask).toBeVisible();
  };
  await signOut();
  await ask.getByRole("button", { name: "Cancel" }).click();
  await expect(box).toHaveValue("Keep this draft");
  problems.allow(/status of 503/);
  await page.route("**/v1/session", (route) => route.fulfill({ status: 503 }), { times: 1 });
  await signOut();
  await ask.getByRole("button", { name: "Sign out" }).click();
  await expect(page.getByText(/server is busy/i)).toBeVisible();
  expect(await drafts()).toContain("Keep this draft");
  await expect(box).toHaveValue("Keep this draft");
  expect(await drive.read("plan.md")).toBe("First");
  await signOut();
  await ask.getByRole("button", { name: "Sign out" }).click();
  // The sign-in heading can appear in the editor before the new document loads.
  await expect(page).toHaveURL(client.url + "/");
  await expect(button(page)).toHaveCount(0);
  await expect(page.getByRole("heading", { name: "Sign in to Bonito Drive" })).toBeVisible();
  forgive(problems);
  expect(await drafts()).toEqual([]);
});

test("the account remains available if a drive link no longer works", async ({ page, client, signIn, server }) => {
  const drives = [await client.send("GET", "/v1/drives/Field%20notes")];
  await page.route("**/v1/drives", (route) => route.request().method() === "GET" ? route.fulfill({ json: { drives } }) : route.continue());
  await signIn();
  await page.goto(server.url + "/files/missing");
  await expect(page.getByRole("heading", { name: "You cannot open this drive" })).toBeVisible();
  const side = page.getByRole("navigation", { name: "Drives" });
  await side.getByRole("link", { name: "Field notes" }).click();
  await expect(page.getByRole("navigation", { name: "Drive", exact: true })).toBeVisible();
  await page.goBack();
  await expect(side).toBeVisible();
  await button(page).click();
  await choose(page, /My drives/);
  await page.getByRole("link", { name: /Field notes/ }).click();
  await page.getByRole("link", { name: "Open drive" }).click();
  await expect(page.getByRole("navigation", { name: "Drive", exact: true })).toBeVisible();
});

test("many drives can be switched from a drive link that no longer works", async ({ page, client, signIn, server }) => {
  const real = await client.send("GET", "/v1/drives/Field%20notes");
  const drives = [real, ...Array.from({ length: 6 }, (_, i) => ({ ...real, id: `${real.id}-${i}`, name: `Extra ${i}` }))];
  await page.route("**/v1/drives", (route) => route.request().method() === "GET" ? route.fulfill({ json: { drives } }) : route.continue());
  await signIn();
  await page.goto(server.url + "/files/missing");
  await page.getByRole("navigation", { name: "Drives" }).getByRole("button", { name: "Switch drive…" }).click();
  await page.getByRole("dialog").getByRole("link", { name: /Field notes/ }).click();
  await expect(page).toHaveURL(new RegExp(`/files/${real.id}`));
  await expect(page.getByRole("navigation", { name: "Drive", exact: true })).toBeVisible();
});

test("a storage failure does not pretend to save a startup choice", async ({ page, signIn, client }) => {
  const first = await client.drive();
  await page.addInitScript(() => {
    Object.defineProperty(window, "localStorage", { get() { throw new Error("storage unavailable"); } });
  });
  await signIn();
  await button(page).click();
  await choose(page, /My drives/);
  const list = page.getByRole("main", { name: "My drives" });
  await list.getByLabel("Open at startup").selectOption({ label: first.name });
  await expect(list.getByRole("alert")).toContainText("Allow storage");
  await expect(list.getByLabel("Open at startup")).toHaveValue("");
  await list.getByRole("link", { name: first.name }).click();
  const startup = page.getByRole("switch", { name: /Open at startup/ });
  await startup.click();
  await expect(startup).not.toBeChecked();
  await expect(page.getByRole("alert")).toContainText("Allow storage");
  await page.getByRole("link", { name: "Open drive" }).click();
  await expect(page).toHaveURL(first.url());
});
