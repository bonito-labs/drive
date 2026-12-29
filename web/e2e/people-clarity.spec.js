import { dialog, expect, test } from "./helpers.js";

test.use({ seed: "demo", viewport: { width: 740, height: 844 } });

test("People explains who can read files and what changes before leaving, removing or promoting someone", async ({ page, client, signIn }) => {
  expect(client.url).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
  const { id, base } = await client.drive();
  await client.send("PATCH", base, { name: "Team notes" });
  const { members } = await client.send("GET", "/v1/drives/Field%20notes/members");
  const member = (name) => members.find(({ user }) => user.name === name).user.id;
  await client.send("PUT", base + "/members/" + member("Tom Becker"), { role: "editor" });
  await client.send("PUT", base + "/members/" + member("Mei Lin"), { role: "owner" });
  const writes = [];
  await page.route("**/*", (route) => {
    const req = route.request();
    if (!req.url().startsWith(client.url + "/")) return route.abort();
    if (req.method() !== "GET" && req.url().startsWith(client.url + "/v1/drives/" + id + "/members")) {
      writes.push(req.method());
      return route.abort();
    }
    return route.continue();
  });
  await signIn();
  await page.goto(client.url + "/people/" + id);
  const people = page.getByRole("list", { name: "People in this drive" });
  const rows = people.getByRole("listitem");
  await expect(rows).toHaveCount(3);
  expect(await rows.evaluateAll((items) => items.every((el) => el.scrollWidth <= el.clientWidth))).toBe(true);
  const before = await rows.allTextContents();
  await expect(page.getByRole("heading", { name: "Team notes 3 members", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: /^File links (None|No active links|\d+ files?)$/ })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);

  const box = dialog(page);
  const cancel = box.getByRole("button", { name: "Cancel", exact: true });
  const confirmation = async (name) => {
    await expect(box).toHaveAccessibleName(name);
    await expect(cancel).toBeFocused();
    expect(await box.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  };

  await people.getByRole("button", { name: "Remove Tom Becker" }).press("Enter");
  await confirmation("Remove Tom Becker from Team notes?");
  await expect(box).toContainText("They and their agents lose access to this drive.");
  await expect(box).toContainText("Their file links stop working.");
  await expect(box).toContainText(/files and drafts stay/i);
  await expect(box).toContainText(/other people['’]s links/i);
  await expect(box).toContainText(/downloaded copies/i);
  await page.keyboard.press("Escape");
  await expect(box).toHaveCount(0);

  await people.getByRole("button", { name: "Leave this drive" }).press("Enter");
  await confirmation("Leave Team notes?");
  await expect(box).toContainText("You and your agents lose access to this drive.");
  await expect(box).toContainText("Your file links and invites stop working.");
  await cancel.press("Enter");
  await expect(box).toHaveCount(0);

  await people.getByRole("button", { name: /^Role of Tom Becker: Editor/ }).press("Enter");
  await page.getByRole("menuitemradio", { name: /^Owner:/ }).press("Enter");
  await confirmation("Make Tom Becker an owner of Team notes?");
  await expect(box).toContainText("delete this drive");
  await expect(box.getByRole("button", { name: "Make owner", exact: true })).toBeInViewport({ ratio: 1 });
  await cancel.press("Enter");
  await expect(box).toHaveCount(0);
  await expect(rows).toHaveText(before);
  expect(writes).toEqual([]);
});

test("a confirmed owner change and removal affect only the named drive", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Plan.md": "Keep this" });
  const name = "Field notes for the spring migration survey";
  await client.send("PATCH", drive.base, { name });
  const { members } = await client.send("GET", "/v1/drives/Field%20notes/members");
  const tom = members.find(({ user }) => user.name === "Tom Becker");
  await client.send("PUT", drive.base + "/members/" + tom.user.id, { role: "editor" });
  await signIn();
  await page.setViewportSize({ width: 640, height: 568 });
  await page.goto(drive.url("", "people"));
  const scope = page.getByRole("heading", { name: `${name} 2 members` });
  const roster = page.getByRole("list", { name: "People in this drive" });
  await expect(scope).toBeInViewport({ ratio: 1 });
  expect(await roster.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  expect(await scope.evaluate((el) => el.scrollWidth <= el.clientWidth && el.scrollHeight <= el.clientHeight)).toBe(true);

  await page.getByRole("button", { name: /^Role of Tom Becker: Editor/ }).click();
  await page.getByRole("menuitemradio", { name: /^Owner:/ }).click();
  await expect(dialog(page)).toHaveAccessibleName(`Make Tom Becker an owner of ${name}?`);
  await dialog(page).getByRole("button", { name: "Make owner" }).click();
  await expect(page.getByRole("button", { name: /^Role of Tom Becker: Owner/ })).toBeVisible();
  await expect(page.getByRole("button", { name: "Leave this drive" })).toBeInViewport({ ratio: 1 });
  const updated = await client.send("GET", drive.base + "/members");
  expect(updated.members.find(({ user }) => user.id === tom.user.id).role).toBe("owner");
  await page.getByRole("button", { name: "Remove Tom Becker" }).click();
  await expect(dialog(page)).toHaveAccessibleName(`Remove Tom Becker from ${name}?`);
  await expect(dialog(page)).toContainText("Their file links and invites stop working.");
  await dialog(page).getByRole("button", { name: "Remove", exact: true }).click();
  await expect(page.getByRole("heading", { name: `${name} Only you` })).toBeVisible();
  await expect(page.getByRole("button", { name: "Leave this drive" })).toHaveCount(0);
  expect(await drive.read("Plan.md")).toBe("Keep this");
  expect((await client.send("GET", "/v1/drives/Field%20notes/members")).members).toEqual(members);
});

test("what a page is for looks like a button", async ({ page, client, server, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  await signIn();
  for (const [path, name] of [["people", "Invite someone"], ["access", "Connect an agent"], ["files/README.md", "Edit"]]) {
    const [view, file] = path.split("/");
    await page.goto(`${server.url}/${view}/${id}${file ? `/${file}` : ""}`);
    await expect(page.getByRole("button", { name, exact: true })).not.toHaveCSS("border-top-color", "rgba(0, 0, 0, 0)");
  }
});
