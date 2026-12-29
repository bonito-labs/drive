import { expect, test } from "./helpers.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });

test("a second save sent before the first is found to have arrived does not clash with it", async ({ page, client, signIn, problems }) => {
  problems.allow(/(?:ERR_FAILED|access control checks|Failed to load resource).*\/commits|\/commits.*access control checks/i);
  const drive = await client.drive({ "plan.txt": "one\ntwo\n" });
  const initial = await drive.stat("plan.txt");
  await signIn();
  await page.goto(drive.url("plan.txt"));
  await button(page, "Edit").click();
  const box = page.getByRole("textbox", { name: "Text of plan.txt" });
  await expect(box).toBeFocused();
  await box.fill("arrived\n");
  const asked = Promise.withResolvers();
  const held = Promise.withResolvers();
  // The editor reads the new version to find out that it is its own. That answer waits here.
  await page.route((url) => url.pathname === `${drive.base}/manifest`, async (route) => {
    asked.resolve();
    await held.promise;
    await route.continue();
  }, { times: 1 });
  // Keep this handler installed while the first manifest is held.
  let lose = true;
  await page.route("**/commits", async (route) => {
    if (!lose) return route.continue();
    await route.fetch();
    await route.abort();
  });
  try {
    await button(page, "Save").click();
    await asked.promise;
    expect(await drive.read("plan.txt")).toBe("arrived\n");
    lose = false;
    await box.fill("arrived and more\n");
    await button(page, "Save").click();
    await expect(page.getByRole("status").filter({ hasText: /^(Saved|Not saved\..*)$/ })).toHaveText("Saved");
  } finally {
    held.resolve();
  }
  await expect(box).toHaveValue("arrived and more\n");
  await expect(page.locator(".notice")).toHaveCount(0);
  expect(await drive.read("plan.txt")).toBe("arrived and more\n");
  expect((await drive.stat("plan.txt")).rev).toBe(initial.rev + 2);
});

const state = (page) => page.locator(".save-state");
const more = "arrived and more\n";
const latest = "arrived and more, still typing\n";

// A real commit reaches the drive. Its answer fails, and the editor's first check of the change is still pending.
async function whileChecking(page, client, signIn, problems, work) {
  problems.allow(/status of 500 .*\/commits$/);
  const drive = await client.drive({ "plan.txt": "one\ntwo\n" });
  const original = await drive.stat("plan.txt");
  await signIn();
  await page.goto(drive.url("plan.txt"));
  await button(page, "Edit").click();
  const box = page.getByRole("textbox", { name: "Text of plan.txt" });
  const save = button(page, "Save");
  await expect(box).toBeFocused();
  const sent = [];
  const commits = `**${drive.base}/commits`;
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === drive.base + "/commits") {
      const { key, ops } = request.postDataJSON();
      sent.push({ key, base: ops[0].base });
    }
  });
  const read = Promise.withResolvers();
  await page.route((url) => url.pathname === drive.base + "/manifest" && url.searchParams.get("id") === original.id
    && Number(url.searchParams.get("rev")) > original.rev, (route) => read.resolve(route), { times: 1 });
  let firstReply = true;
  await page.route(commits, async (route) => {
    if (!firstReply) return route.continue();
    firstReply = false;
    const response = await route.fetch();
    expect(response.ok()).toBe(true);
    await route.fulfill({ status: 500, json: { error: { code: "internal", message: "The first reply was lost." } } });
  });
  await box.fill("arrived\n");
  await save.click();
  const pending = await read.promise;
  let late;
  try {
    await expect(save).toBeEnabled();
    await expect(state(page)).toHaveText("Unsaved");
    expect(await drive.read("plan.txt")).toBe("arrived\n");
    const first = await drive.stat("plan.txt");
    expect(first.rev).toBe(original.rev + 1);
    expect(sent).toHaveLength(1);
    await box.fill(more);
    late = await work({ drive, box, save, original, first, sent, commits });
  } finally {
    if (late === "fail") await pending.fulfill({ status: 500 });
    else await pending.continue();
    if (late) {
      const response = await pending.request().response();
      expect(response.status()).toBe(late === "fail" ? 500 : 200);
      await response.finished();
      await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    }
  }
}

test("the second save does not consume later typing or send it twice", async ({ page, client, signIn, problems }) => {
  await whileChecking(page, client, signIn, problems, async ({ drive, box, save, original, first, sent, commits }) => {
    const writing = Promise.withResolvers();
    await page.route(commits, (route) => writing.resolve(route), { times: 1 });
    await save.click();
    const pending = await writing.promise;
    try {
      await expect(state(page)).toHaveText("Saving…");
      await expect(save).toBeDisabled();
      await box.fill(latest);
      await box.press("ControlOrMeta+s");
      expect(sent.map((item) => item.base)).toEqual([original.rev, first.rev]);
      expect(await drive.read("plan.txt")).toBe("arrived\n");
    } finally {
      await pending.continue();
    }
    await expect(state(page)).toHaveText("Unsaved");
    await expect(box).toHaveValue(latest);
    expect(await drive.read("plan.txt")).toBe(more);
    await save.click();
    await expect(state(page)).toHaveText("Saved");
    expect(await drive.read("plan.txt")).toBe(latest);
    expect((await drive.stat("plan.txt")).rev).toBe(original.rev + 3);
    expect(new Set(sent.map(({ key }) => key)).size).toBe(3);
    expect(sent).toHaveLength(3);
  });
});

test("an overlapping edit from a second client still needs Compare", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits$/);
  await whileChecking(page, client, signIn, problems, async ({ drive, box, save, sent }) => {
    await drive.write("plan.txt", "someone else\n");
    await save.click();
    await expect(button(page, "Compare")).toBeVisible();
    await expect(state(page)).toHaveText("Unsaved");
    await expect(box).toHaveValue(more);
    expect(sent).toHaveLength(2);
    expect(await drive.read("plan.txt")).toBe("someone else\n");
    await button(page, "Compare").click();
    const dialog = page.getByRole("dialog", { name: "Compare changes" });
    await expect(dialog).toContainText("someone else");
    await expect(dialog).toContainText("arrived and more");
  });
});

test("a failed check keeps the new words and makes no write until a fresh click", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 500 .*\/stat\?id=/);
  await whileChecking(page, client, signIn, problems, async ({ drive, box, save, first, sent }) => {
    await page.route((url) => url.pathname === drive.base + "/stat" && url.searchParams.get("id") === first.id,
      (route) => route.fulfill({ status: 500, json: { error: { code: "internal", message: "Could not check the earlier save." } } }), { times: 1 });
    await save.click();
    await expect(page.getByRole("alert")).toContainText("Could not check the earlier save.");
    await expect(state(page)).toHaveText("Unsaved");
    await expect(box).toHaveValue(more);
    await expect(save).toBeEnabled();
    expect(sent).toHaveLength(1);
    expect(await drive.read("plan.txt")).toBe("arrived\n");
    await save.press("Enter");
    await expect(state(page)).toHaveText("Saved");
    expect(await drive.read("plan.txt")).toBe(more);
    expect(sent).toHaveLength(2);
    expect(sent[1].base).toBe(first.rev);
  });
});

for (const via of ["Go back", "Continue"]) {
  test(`${via} keeps track of the earlier save even before the change feed confirms it`, async ({ page, client, signIn, problems }) => {
    await whileChecking(page, client, signIn, problems, async ({ drive, box, save, first, sent }) => {
      if (via === "Go back") {
        await page.locator(".crumb").first().click();
        await expect(page).toHaveURL(drive.url());
      } else {
        await button(page, "Keep draft").click();
      }
      await expect(box).toHaveCount(0);
      await button(page, via).click();
      await expect(box).toHaveValue(more);
      await save.click();
      await expect(state(page)).toHaveText("Saved");
      expect(sent).toHaveLength(2);
      expect(sent[1].base).toBe(first.rev);
      expect(await drive.read("plan.txt")).toBe(more);
      return "finish";
    });
    expect(await page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith("bonito.draft:")))).toEqual([]);
  });
}

test("a failed late check cannot announce a newer version after a confirmed save", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 500 .*\/manifest\?/);
  await whileChecking(page, client, signIn, problems, async ({ save, drive }) => {
    await save.click();
    await expect(state(page)).toHaveText("Saved");
    expect(await drive.read("plan.txt")).toBe(more);
    return "fail";
  });
  await expect(page.locator(".notice")).toHaveCount(0);
  await expect(button(page, "Save")).toBeDisabled();
});
