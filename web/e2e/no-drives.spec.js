import { Client, dialog, drivesNav, expect, forgive, test } from "./helpers.js";

test.use({ seed: "empty" });

async function join(page, client, role, name) {
  const drive = await client.drive();
  const { url } = await client.send("POST", `${drive.base}/invites`, { role });
  await page.goto(url);
  await page.getByLabel("Your name").fill(name);
  await page.getByRole("button", { name: "Join", exact: true }).click();
  await expect(page).toHaveURL(drive.url());
  return drive;
}

const create = (scope) => scope.getByRole("button", { name: "Create a drive" });

async function openAccount(page) {
  await page.getByRole("button", { name: /^You are / }).click();
  await page.getByRole("menuitem", { name: "Settings…" }).click();
  await expect(page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "My profile" })).toBeVisible();
}

test("someone removed from their only drive is not offered a new one", async ({ page, client, problems }) => {
  const drive = await join(page, client, "viewer", "Nia Cole");
  const { members } = await client.send("GET", `${drive.base}/members`);
  const member = members.find((m) => m.user.name === "Nia Cole");
  forgive(problems);
  await page.goto("about:blank");
  await client.send("DELETE", `${drive.base}/members/${member.user.id}`);
  await page.goto(client.url);
  await expect(page.getByRole("heading", { name: "You have no drives yet" })).toBeVisible();
  await expect(page.getByRole("main")).toContainText("Ask a drive's owner for an invite link.");
  await expect(create(page)).toHaveCount(0);
  await openAccount(page);
  await expect(page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: /My drives|Create/ })).toHaveCount(0);
});

for (const [role, name, count] of [["viewer", "Tara Cole", 0], ["editor", "Edie Park", 1]]) {
  test(`a new ${role} ${count ? "is" : "is not"} offered a new drive`, async ({ page, client, problems }) => {
    await join(page, client, role, name);
    forgive(problems);
    await expect(drivesNav(page).getByRole("heading", { name: "Drives" })).toBeVisible();
    await expect(create(drivesNav(page))).toHaveCount(count);
    await openAccount(page);
    await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "My drives" }).click();
    const settings = page.getByRole("main", { name: "My drives" });
    await expect(settings.getByRole("button", { name: "Done" })).toBeVisible();
    await expect(create(settings)).toHaveCount(count);
  });
}

test("an administrator without drives can still create one", async ({ page, viewerServer, problems }) => {
  const client = new Client(viewerServer);
  const only = await client.send("GET", "/v1/drives/Field%20notes");
  await client.send("DELETE", `/v1/drives/${only.id}`);
  await page.goto(viewerServer.signin);
  await expect(page.getByRole("heading", { name: "You have no drives yet" })).toBeVisible();
  forgive(problems);
  await openAccount(page);
  await expect(page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: /My drives|Create/ })).toHaveCount(0);
  await page.keyboard.press("Escape");
  await create(page.getByRole("main")).press("Enter");
  const name = dialog(page).getByRole("textbox", { name: "Name" });
  await expect(name).toBeFocused();
  await name.fill("Reef survey");
  await name.press("Enter");
  await expect(page).toHaveTitle("Reef survey - Bonito Drive");
  const { drives } = await client.send("GET", "/v1/drives");
  expect(drives.map(({ name }) => name)).toEqual(["Reef survey"]);
});

test("My drives follows a change to the only writable drive, even while viewing a different one", async ({ page, client, problems }) => {
  const name = "Mo Gale";
  const home = await join(page, client, "viewer", name);
  forgive(problems);
  const other = await client.drive();
  const { url } = await client.send("POST", `${other.base}/invites`, { role: "editor" });
  await page.goto(url);
  await page.getByRole("button", { name: `Join as ${name}` }).click();
  await expect(page).toHaveURL(other.url());
  const { members } = await client.send("GET", `${other.base}/members`);
  const joined = members.find((m) => m.user.name === name);
  const changeRole = async (role) => {
    await client.send("PUT", `${other.base}/members/${joined.user.id}`, { role });
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  };
  await page.goto(home.url());
  await expect(create(drivesNav(page))).toBeVisible();
  await openAccount(page);
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "My drives" }).click();
  const box = page.getByRole("main", { name: "My drives" });
  const link = box.getByRole("link").filter({ hasText: other.name });
  const done = box.getByRole("button", { name: "Done" });
  await expect(link).toContainText("Can edit");
  await create(box).focus();
  await changeRole("viewer");
  await expect(link).toContainText("Read only");
  await expect(create(box)).toHaveCount(0);
  await expect(done).toBeFocused();
  await changeRole("owner");
  await expect(link).toContainText("Can edit");
  await expect(create(box)).toBeVisible();
  await expect(done).toBeFocused();
  await done.press("Enter");
  await expect(create(drivesNav(page))).toBeVisible();
  await changeRole("viewer");
  await expect(create(drivesNav(page))).toHaveCount(0);
});

test("an unavailable list never looks like an empty account", async ({ page, client, signIn, problems }) => {
  await signIn();
  const requested = Promise.withResolvers(), release = Promise.withResolvers();
  problems.allow(/status of 500 .*\/v1\/drives$/);
  await page.route("**/v1/drives", async (route) => {
    requested.resolve();
    await release.promise;
    return route.fulfill({ status: 500 });
  }, { times: 1 });
  try {
    await page.goto(client.url);
    await requested.promise;
    await expect(page.getByText("Opening Bonito Drive")).toBeVisible();
    await expect(create(page)).toHaveCount(0);
  } finally {
    release.resolve();
  }
  await expect(page.getByRole("heading", { name: "Bonito Drive did not open" })).toBeVisible();
  await expect(page.getByText("You have no drives yet")).toHaveCount(0);
  await expect(create(page)).toHaveCount(0);
  await page.getByRole("button", { name: "Try again" }).press("Enter");
  await expect(create(drivesNav(page))).toBeVisible();
});
