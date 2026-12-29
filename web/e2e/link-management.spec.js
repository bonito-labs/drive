import { dialog, expect, link, test } from "./helpers.js";

test.use({ screenshot: "off", trace: "off", video: "off" });

async function localOnly(context, origin) {
  await context.route("**/*", (route) => route.request().url().startsWith(origin + "/") ? route.fallback() : route.abort());
}

test.beforeEach(async ({ context, client }) => localOnly(context, client.url));

const file = "Terms.md";
const button = (root, name) => root.getByRole("button", { name, exact: true });
const rows = (page) => dialog(page).getByRole("list", { name: "Links that work now" }).getByRole("listitem");
const copy = (page) => button(dialog(page), "Copy the link");
const address = (page) => dialog(page).getByRole("group", { name: "Link", exact: true });
const stop = (root, ref) => root.getByRole("button", { name: new RegExp(`^Stop link.*${ref}`) });

async function openLinks(page) {
  await button(page, "More actions").click();
  await page.getByRole("menuitem", { name: "Share…" }).click();
  await expect(button(dialog(page), "Copy link")).toBeVisible();
}

async function share(page, drive) {
  const seen = { writes: [], posts: 0, gets: 0 };
  await page.exposeFunction("recordLink", (value) => { seen.writes.push(value); });
  await page.addInitScript(() => {
    document.execCommand = () => false;
    Object.defineProperty(navigator, "clipboard", { value: { writeText: (text) => window.recordLink(text) } });
  });
  const path = drive.base + "/links";
  page.on("request", (request) => {
    if (!request.url().endsWith(path)) return;
    if (request.method() === "POST") seen.posts++;
    if (request.method() === "GET") seen.gets++;
  });
  await page.goto(drive.url(file));
  await openLinks(page);
  const created = page.waitForResponse((r) => r.url().endsWith(path) && r.request().method() === "POST");
  await button(dialog(page), "Copy link").click();
  const { id, by, url } = await (await created).json();
  const ref = `${id.slice(4, 8)}\u2011${id.slice(8, 12)}`.toUpperCase();
  await expect(rows(page).locator("code").filter({ hasText: ref })).toBeVisible();
  await expect(copy(page)).toBeEnabled();
  expect(seen.writes.length).toBe(1);
  expect(seen.writes[0] === url && url.startsWith(drive.client.url + "/")).toBe(true);
  return { id, by, ref, seen };
}

async function expectStopped(page, seen) {
  await expect(dialog(page).getByText(/no longer (active|available|works)/i)).toBeVisible();
  await expect.poll(() => address(page).count()).toBe(0);
  await expect(copy(page)).toHaveCount(0);
  expect(seen.writes.length).toBe(1);
  expect(seen.posts).toBe(1);
}

test("two editors can tell links apart and a stopped link cannot be copied over a live one", async ({ page, browser, client, signIn, problems }) => {
  const drive = await client.drive({ [file]: "Agreed terms" });
  const { url } = await client.send("POST", drive.base + "/invites", { role: "editor" });
  await signIn();
  await page.setViewportSize({ width: 1031, height: 820 });
  const context = await browser.newContext({ viewport: { width: 640, height: 568 } });
  try {
    await localOnly(context, client.url);
    const guest = await context.newPage();
    guest.on("pageerror", () => problems.seen.push("Error in the second editor's browser"));
    await guest.goto(url);
    await guest.getByLabel("Your name").fill("Mira Chen");
    const signedIn = guest.waitForResponse((r) => r.status() === 200 && r.url().endsWith("/v1/me"));
    await button(guest, "Join").click();
    const { user } = await (await signedIn).json();
    await expect(link(guest, file)).toBeVisible();
    const mira = await share(guest, drive);
    await button(dialog(guest), "Done").click();
    const ana = await share(page, drive);
    expect(mira.by.user).toBe(user.id);
    expect(mira.by.name).toBe("Mira Chen");
    expect(ana.by.name).toBe("Ana Ruiz");
    expect(mira.by.user).not.toBe(ana.by.user);
    expect(mira.ref).not.toBe(ana.ref);
    expect(mira.seen.writes[0] !== ana.seen.writes[0]).toBe(true);

    await openLinks(guest);
    for (const viewer of [guest, page]) {
      await expect(rows(viewer)).toHaveCount(2);
      for (const made of [mira, ana]) {
        const row = rows(viewer).filter({ hasText: made.by.name });
        await expect(row.locator("code")).toHaveText(made.ref);
        await expect(stop(row, made.ref)).toBeVisible();
      }
      expect(await dialog(viewer).evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    }

    const revoke = stop(dialog(guest), ana.ref);
    await revoke.focus();
    await expect(revoke).toBeFocused();
    const stopped = guest.waitForResponse((r) => r.request().method() === "DELETE" && r.url().endsWith(drive.base + "/links/" + ana.id));
    await guest.keyboard.press("Enter");
    expect((await stopped).status()).toBe(204);
    await expect(rows(guest)).toHaveCount(1);
    await expect(rows(guest).locator("code")).toHaveText(mira.ref);
    await expect(button(rows(guest), "Stop link")).toBeVisible();

    // Use the still-open control without first bringing the owner's window to the front.
    await expect(copy(page)).toBeEnabled();
    const before = ana.seen.gets;
    await copy(page).evaluate((el) => el.click());
    await expectStopped(page, ana.seen);
    expect(ana.seen.gets).toBeGreaterThan(before);
    await expect(rows(page).locator("code")).toHaveText(mira.ref);
    const { links } = await client.send("GET", drive.base + "/links");
    expect(links.map((item) => item.id)).toEqual([mira.id]);
  } finally {
    await context.close();
  }
});

test("a failed check needs a retry and a fresh copy action", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ [file]: "Saved" });
  await signIn();
  const { seen } = await share(page, drive);
  problems.allow(/status of 500 .*\/links$/);
  await page.route("**" + drive.base + "/links", (route) => route.fulfill({ status: 500 }), { times: 1 });
  await copy(page).press("Enter");
  const warning = dialog(page).getByRole("alert").filter({ hasText: "Could not check" });
  await expect(warning).toBeVisible();
  await expect(dialog(page).getByRole("button", { name: "Copy the link", disabled: false })).toHaveCount(0);
  expect(seen.writes.length).toBe(1);
  const failed = seen.gets;
  await button(dialog(page), "Try again").press("Enter");
  await expect(warning).toHaveCount(0);
  await expect(copy(page)).toBeEnabled();
  expect(seen.gets).toBeGreaterThan(failed);
  expect(seen.writes.length).toBe(1);
  const retried = seen.gets;
  await copy(page).press("Enter");
  await expect.poll(() => seen.writes.length).toBe(2);
  expect(seen.gets).toBeGreaterThan(retried);
  expect(seen.writes[1] === seen.writes[0]).toBe(true);

  await expect(copy(page)).toBeEnabled();
  await page.evaluate(() => {
    window.blockedWrites = 0;
    navigator.clipboard.writeText = async () => {
      window.blockedWrites++;
      throw new DOMException("Blocked", "NotAllowedError");
    };
  });
  await copy(page).press("Enter");
  await expect(dialog(page).getByText(/select the link and copy it|copy .*manually/i)).toBeVisible();
  await expect(address(page)).toBeFocused();
  expect(await address(page).evaluate((el) => getSelection().toString() === el.textContent)).toBe(true);
  expect(await page.evaluate(() => window.blockedWrites)).toBeGreaterThan(0);
  expect(seen.writes.length).toBe(2);
  expect(seen.posts).toBe(1);
});

test("returning to the window drops a stopped link and ignores the same file in a draft", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [file]: "Terms" });
  const draft = await client.send("POST", drive.base + "/drafts", { name: "Alternative" });
  const { id: entry } = await drive.stat(file);
  await client.send("POST", `/v1/drives/${draft.id}/links`, { id: entry });
  await signIn();
  const { id, seen } = await share(page, drive);
  await expect(rows(page)).toHaveCount(1);
  await client.send("DELETE", drive.base + "/links/" + id);
  const before = seen.gets;
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expectStopped(page, seen);
  expect(seen.gets).toBeGreaterThan(before);
  await expect(rows(page)).toHaveCount(0);
});
