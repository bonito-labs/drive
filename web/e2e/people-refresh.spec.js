import { expect, forgive, link, test, toast } from "./helpers.js";

const focus = (page) => page.evaluate(() => dispatchEvent(new Event("focus")));

// Keep the server's first answer until a later change has reached the screen.
async function holdAnswer(page, url) {
  const held = Promise.withResolvers();
  await page.route(url, async (route) => held.resolve({ route, response: await route.fetch() }), { times: 1 });
  return async (change) => {
    const { route, response } = await held.promise;
    try {
      await change();
    } finally {
      const finished = page.waitForEvent("requestfinished", (request) => request === route.request());
      await route.fulfill({ response });
      await finished;
    }
    await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  };
}

async function invite(client) {
  const drive = await client.drive({ "a.txt": "a" });
  const { url } = await client.send("POST", `${drive.base}/invites`, { role: "editor" });
  return { drive, url };
}

async function accept(page, url, name) {
  await page.goto(url);
  await page.getByLabel("Your name").fill(name);
  await page.getByRole("button", { name: "Join", exact: true }).click();
  await expect(link(page, "a.txt")).toBeVisible();
}

async function joinElsewhere(browser, url, name) {
  const other = await browser.newPage();
  try {
    await accept(other, url, name);
  } finally {
    await other.close();
  }
}

async function join(page, client, problems, name) {
  const { drive, url } = await invite(client);
  await accept(page, url, name);
  forgive(problems);
  const { members } = await client.send("GET", `${drive.base}/members`);
  const member = members.find(({ user }) => user.name === name);
  return { drive, change: (role) => client.send("PUT", `${drive.base}/members/${member.user.id}`, { role }) };
}

test("a new member replaces an open invite when the owner returns", async ({ page, browser, client, signIn }) => {
  const { drive, url } = await invite(client);
  await signIn();
  await page.goto(drive.url("", "people"));
  const open = page.getByRole("list", { name: "Open invites" });
  await expect(open).toBeVisible();
  await joinElsewhere(browser, url, "Mara Lin");
  await focus(page);
  await expect(page.getByRole("button", { name: /^Role of Mara Lin: Editor/ })).toBeVisible();
  await expect(open).toHaveCount(0);
});

test("an owner can reverse a role change before the roster refreshes", async ({ page, browser, client, signIn }) => {
  const { drive, url } = await invite(client);
  await joinElsewhere(browser, url, "Bea Park");
  await signIn();
  await page.goto(drive.url("", "people"));
  const role = page.getByRole("button", { name: /^Role of Bea Park/ });
  await role.click();
  const beforeRefresh = await holdAnswer(page, "**/members");
  await page.getByRole("menuitemradio", { name: /^Viewer:/ }).click();
  await expect(toast(page, "Bea Park is now a viewer.")).toBeVisible();
  await beforeRefresh(async () => {
    await role.click();
    await page.getByRole("menuitemradio", { name: /^Editor:/ }).click();
    await expect(toast(page, "Bea Park is now an editor.")).toBeVisible();
  });
  await expect(role).toHaveText("Editor");
  await page.reload();
  await expect(role).toHaveText("Editor");
});

test("People shows changes between editor and owner on focus", async ({ page, client, problems }) => {
  const { drive, change } = await join(page, client, problems, "Nora Gale");
  await page.goto(drive.url("", "people"));
  const roster = page.getByRole("list", { name: "People in this drive" });
  const nora = roster.getByRole("listitem").filter({ hasText: "Nora Gale" });
  const invite = page.getByRole("button", { name: "Invite someone" });
  await expect(nora).toContainText("Editor");
  await change("owner");
  await focus(page);
  await expect(invite).toBeVisible();
  await expect(nora).toContainText("Owner");
  await change("editor");
  await focus(page);
  await expect(nora).toContainText("Editor");
  await expect(invite).toHaveCount(0);
});

test("a late drive list cannot restore the previous role", async ({ page, client, problems }) => {
  const { change } = await join(page, client, problems, "Ina Romero");
  const create = page.getByRole("button", { name: "New", exact: true });
  await expect(create).toBeVisible();
  const beforeRefresh = await holdAnswer(page, "**/v1/drives");
  await focus(page);
  await beforeRefresh(async () => {
    await change("viewer");
    await focus(page);
    await expect(create).toHaveCount(0);
  });
  await expect(create).toHaveCount(0);
});

test("a load error lines up with the page title", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 503/);
  const drive = await client.drive({ "a.txt": "a" });
  await signIn();
  await page.route("**/v1/drives/*/members", (route) => route.fulfill({ status: 503, json: { error: { code: "busy", message: "The server is busy." } } }));
  await page.goto(drive.url("", "people"));
  const error = page.locator(".settings-window .notice");
  await expect(error).toBeVisible();
  const title = await page.getByRole("heading", { name: "People", exact: true }).boundingBox();
  expect(Math.abs((await error.boundingBox()).x - title.x)).toBeLessThan(1);
});
