import { Client, dialog, drivesNav, expect, forgive, link, newFolder, rename, row, showFileMode, test, toast } from "./helpers.js";

const refusal = (status, error) => ({ status, contentType: "application/json", body: JSON.stringify({ error }) });

test("a sign-in link never replaces who is signed in without asking", async ({ page, browser, client, signIn, problems }) => {
  problems.allow(/status of 403/);
  await signIn();
  await page.goto((await client.send("POST", "/v1/session/links", {})).url);
  await expect(drivesNav(page)).toBeVisible();

  const drive = await client.drive();
  const invite = await client.send("POST", `${drive.base}/invites`, { role: "viewer" });
  const joined = await client.send("POST", "/v1/join", { code: new URL(invite.url).hash.slice(1).split(".")[0], name: "Mallory" }, { Authorization: "" });
  const { url } = await new Client({ url: client.url, token: joined.token.secret }).send("POST", "/v1/session/links", {});
  await page.goto(url);
  await expect(page.getByRole("heading", { name: /^You are signed in as/ })).toBeVisible();
  await expect(page.getByText("This link switches accounts. Files you add after switching could go to the person who sent it.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Switch to the other person" })).toBeVisible();
  expect(page.url()).not.toContain("#");
  await page.getByRole("button", { name: /^Stay signed in/ }).click();
  await expect(drivesNav(page)).toBeVisible();

  const other = await browser.newContext();
  const second = await other.newPage();
  await second.goto(url);
  await expect(drivesNav(second)).toBeVisible();
  await other.close();
  forgive(problems);
});

test("a link to approve a computer still asks for the code", async ({ page, server, signIn }) => {
  await signIn();
  await page.goto(`${server.url}/device#ABCD-EFGH`);
  await expect(page.getByLabel("The code its terminal shows")).toHaveValue("");
  await expect(page.getByRole("button", { name: "Let it in" })).toHaveCount(0);
});

test("a large delete that stops halfway says so and can be undone", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409/);
  const drive = await client.drive(Object.fromEntries(Array.from({ length: 1200 }, (_, i) => [`f${i}.txt`, "x"])));
  await signIn();
  await page.goto(drive.url());
  const listed = (n) => expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", String(n + 1));
  await listed(1200);
  await row(page, "f0.txt").focus();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("Delete");
  await expect(dialog(page)).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(dialog(page)).toHaveCount(0);
  expect((await client.send("GET", `${drive.base}/entries?limit=1000`)).entries.length).toBe(1000);
  await expect(page.getByText("1,200 items selected")).toBeVisible();

  let sent = 0;
  await page.route("**/commits", (route) => (++sent === 2 ? route.fulfill(refusal(409, { code: "stale", message: "Old.", op: 3 })) : route.continue()));
  await page.keyboard.press("Delete");
  await dialog(page).getByRole("button", { name: "Move to trash" }).click();
  const told = toast(page, "Moved 1,000 of 1,200 items to the trash. Recent changes kept the remaining items in place.");
  await expect(told).toBeVisible();
  await listed(200);
  expect(await drive.paths()).toHaveLength(200);
  await told.getByRole("button", { name: "Undo" }).click();
  await expect(toast(page, "Put 1,000 items back.")).toBeVisible();
  await listed(1200);
});

test("deleting a folder explains who loses it, and a stale delete keeps everything", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409/);
  const drive = await client.drive({ "folder/a.txt": "a", "keep.txt": "k" });
  await signIn();
  await page.goto(drive.url());
  await page.route("**/commits", (route) => route.fulfill(refusal(409, { code: "stale", message: "Old." })));
  await row(page, "folder").click({ button: "right" });
  await page.getByRole("menuitem", { name: "Move to trash" }).click();
  const ask = dialog(page);
  await expect(ask).toContainText("Everything inside goes with it for everyone in this drive. You can put it back from the trash.");
  await ask.getByRole("button", { name: "Move to trash" }).click();
  await expect(toast(page, "Nothing was deleted. Review the latest changes and try again.")).toBeVisible();
  expect(await drive.paths()).toEqual(["folder/", "folder/a.txt", "keep.txt"]);
});

test("1,200 files come back from the trash together, and go again", async ({ page, client, signIn }) => {
  const drive = await client.drive(Object.fromEntries(Array.from({ length: 1200 }, (_, i) => [`f${i}.txt`, "x"])));
  const list = async () => (await client.send("GET", `${drive.base}/entries?limit=1000`)).entries.length;
  await signIn();
  await page.goto(drive.url());
  await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "1201");
  await page.keyboard.press("ControlOrMeta+a");
  await page.getByRole("button", { name: "Move to trash" }).click();
  await dialog(page).getByRole("button", { name: "Move to trash" }).click();
  await expect(toast(page, "Moved 1,200 items to the trash.")).toBeVisible();
  await page.goto(drive.url("", "trash"));
  await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "1201");
  await page.getByRole("grid").focus();
  await page.keyboard.press("ControlOrMeta+a");
  await expect(page.getByText("1,200 items selected")).toBeVisible();
  await page.getByRole("button", { name: "Put back", exact: true }).first().click();
  const back = toast(page, "Put back 1,200 items.");
  await expect(back).toBeVisible();
  expect(await list()).toBe(1000);
  await back.getByRole("button", { name: "Undo" }).click();
  await expect(toast(page, "Moved 1,200 items to the trash again.")).toBeVisible();
  expect(await list()).toBe(0);
});

test("a rename that someone else got to first", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409/);
  const drive = await client.drive({ "a.txt": "a" });
  await signIn();
  await page.goto(drive.url());
  await row(page, "a.txt").focus();
  await page.keyboard.press("F2");
  await rename(page).fill("mine.txt");
  let entry = await drive.stat("a.txt");
  await drive.commit([{ kind: "move", id: entry.id, base: entry.rev, to: "theirs.txt" }]);
  // What was typed stays while the list catches up, and the person is told before their name wins.
  await expect(link(page, "a.txt")).toHaveCount(0);
  await expect(rename(page)).toHaveValue("mine.txt");
  await page.keyboard.press("Enter");
  await expect(toast(page, "Someone just renamed this to theirs.txt")).toBeVisible();
  await drive.write("theirs.txt", "new content does not stand in the way");
  await page.keyboard.press("Enter");
  await expect(link(page, "mine.txt")).toBeVisible();
  expect(await drive.paths()).toEqual(["mine.txt"]);
});

test("a drive that is deleted while it is open", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 40[34]|Failed to load resource|EventSource|\/events/);
  const drive = await client.drive({ "a.txt": "a" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "a.txt")).toBeVisible();
  await client.send("DELETE", drive.base);
  await expect(page.getByRole("heading", { name: "You cannot open this drive" })).toBeVisible({ timeout: 12_000 });
});

test("a role that was taken away takes the buttons away", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 403/);
  const drive = await client.drive({ "a.txt": "a" });
  await signIn();
  await page.goto(drive.url());
  await expect(page.getByRole("button", { name: "New", exact: true })).toBeVisible();
  await page.route("**/v1/drives", async (route) => {
    const answer = await route.fetch();
    const body = await answer.json();
    for (const one of body.drives ?? body) one.write = false;
    await route.fulfill({ response: answer, json: body });
  });
  await page.route("**/commits", (route) => route.fulfill(refusal(403, { code: "forbidden", message: "You can only read this drive." })));
  await newFolder(page);
  await expect(toast(page, "only read")).toBeVisible();
  await expect(page.getByRole("button", { name: "New", exact: true })).toHaveCount(0);
});

test("signing out in another tab closes what was open here", async ({ page, context, client, signIn, problems }) => {
  problems.allow(/status of 401|EventSource|\/events/);
  const drive = await client.drive({ "a.txt": "a" });
  await signIn();
  await page.goto(drive.url());
  await page.getByRole("button", { name: "New", exact: true }).click();
  await page.getByRole("menuitem", { name: "New note…" }).click();
  const second = await context.newPage();
  await second.goto(drive.url());
  await second.getByRole("button", { name: /^You are/ }).click();
  await second.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(drivesNav(second)).toHaveCount(0);
  const create = dialog(page).getByRole("button", { name: "Create note" });
  await create.click({ timeout: 2000 }).catch(() => {});
  await expect(dialog(page)).toHaveCount(0);
  await expect(page.getByRole("heading", { name: "You are signed out" })).toBeVisible();
});

test("files that would drown the page", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "wide.csv": `${",".repeat(60_000)}\n1,2`, "odd.md": "[stray](#%) and [there](#100%25)" });
  await drive.write("long.txt", "a\n".repeat(200_000));
  await drive.write("long.txt", "b\n".repeat(200_000));
  await signIn();
  await page.goto(drive.url("wide.csv"));
  await expect(page.getByText("The first 200 of 60,001 columns.")).toBeVisible();
  await expect(page.locator(".sheet th")).toHaveCount(200);

  await page.goto(drive.url("long.txt"));
  await showFileMode(page, "Changes");
  await expect(page.locator(".diff .line")).toHaveCount(4000, { timeout: 15_000 });
  await expect(page.getByRole("button", { name: "Show more, 396,000 lines left" })).toBeVisible();

  await page.goto(drive.url("odd.md"));
  await page.getByRole("link", { name: "stray" }).click();
  await expect(page.locator(".prose")).toBeVisible();
});

test("a long drive name leaves room for where you are", async ({ page, client, signIn }) => {
  const { id } = await client.send("POST", "/v1/drives", { name: "A very long name for a drive ".repeat(3).trim() });
  await client.send("POST", `/v1/drives/${id}/commits`, { key: crypto.randomUUID(), ops: [{ kind: "mkdir", path: "Quarterly reports" }] });
  await page.setViewportSize({ width: 640, height: 800 });
  await signIn();
  await page.goto(`${client.url}/files/${id}/Quarterly%20reports`);
  const here = page.locator(".crumb[aria-current]");
  await expect(page.getByRole("heading", { name: "This folder is empty" })).toBeVisible();
  await expect(page.getByRole("button", { name: "New", exact: true })).toBeVisible();
  await expect(here).toHaveText("Quarterly reports");
  await expect.poll(() => here.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  const [back, crumb, add] = await Promise.all([page.getByRole("button", { name: "Back" }), here, page.getByRole("button", { name: "New", exact: true })].map((one) => one.boundingBox()));
  expect(back.x + back.width).toBeLessThan(crumb.x + 1);
  expect(crumb.x + crumb.width).toBeLessThan(add.x + 1);
});
