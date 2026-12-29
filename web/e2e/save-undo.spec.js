import { expect, test } from "./helpers.js";

const draftTexts = (page) => page.evaluate(() => Object.keys(localStorage)
  .filter((key) => key.startsWith("bonito.draft:"))
  .map((key) => JSON.parse(localStorage[key]).text));

for (const reload of [false, true]) {
  test(`undo during a save survives ${reload ? "a reload" : "leaving the file and returning"}`, async ({ page, signIn, client }) => {
    const original = "original\n";
    const drive = await client.drive({ "plan.txt": original });
    await signIn();
    await page.goto(drive.url("plan.txt"));
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    const box = page.getByRole("textbox", { name: "Text of plan.txt" });
    await expect(box).toBeFocused();
    await box.press("x");
    await expect(box).toHaveValue("xoriginal\n");
    const held = Promise.withResolvers();
    await page.route(`**${drive.base}/commits`, async (route) => held.resolve({ route, response: await route.fetch() }), { times: 1 });
    const save = page.getByRole("button", { name: "Save", exact: true });
    await save.click();
    const { route, response } = await held.promise;
    expect(response.ok()).toBe(true);
    expect(await drive.read("plan.txt")).toBe("xoriginal\n");
    await expect(save).toBeDisabled();
    await box.press("ControlOrMeta+z");
    await expect(box).toHaveValue(original);
    if (reload) {
      await page.addInitScript(() => {
        window.restoredUndo = Object.keys(localStorage).some((key) => key.startsWith("bonito.draft:")
          && JSON.parse(localStorage[key]).text === "original\n");
      });
      await page.reload();
      expect(await page.evaluate(() => window.restoredUndo)).toBe(true);
      await route.fulfill({ response });
    } else {
      await page.locator(".crumb").first().click();
      await expect(page).toHaveURL(drive.url());
      expect(await draftTexts(page)).toEqual([original]);
      await route.fulfill({ response });
      await expect.poll(() => draftTexts(page)).toEqual([original]);
      await page.goBack();
    }
    await expect(box).toBeEditable();
    await expect(box).toHaveValue(original);
    await expect(save).toBeEnabled();
    expect(await draftTexts(page)).toEqual([original]);
    expect(await drive.read("plan.txt")).toBe("xoriginal\n");
    await save.click();
    if (reload) {
      const compare = page.getByRole("dialog", { name: "Compare changes" });
      await expect(compare).toContainText("xoriginal");
      await compare.getByRole("button", { name: "Use mine" }).click();
    }
    await expect(page.locator(".save-state")).toHaveText("Saved");
    expect(await drive.read("plan.txt")).toBe(original);
    expect(await draftTexts(page)).toEqual([]);
  });
}

test("returning to the original while saving keeps a memory-only warning until those words are saved", async ({ page, signIn, client }) => {
  const original = "original\n";
  const drive = await client.drive({ "plan.txt": original });
  await signIn();
  await page.goto(drive.url("plan.txt") + "?edit=1");
  const box = page.getByRole("textbox", { name: "Text of plan.txt" });
  await expect(box).toBeFocused();
  await page.evaluate(() => {
    const write = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key, value) {
      if (key.startsWith("bonito.draft:")) throw new Error("No room for a draft");
      write.call(this, key, value);
    };
  });
  const warns = () => page.evaluate(() => !window.dispatchEvent(new Event("beforeunload", { cancelable: true })));
  const save = page.getByRole("button", { name: "Save", exact: true });
  await box.fill("sent\n");
  const held = Promise.withResolvers();
  await page.route(`**${drive.base}/commits`, async (route) => held.resolve({ route, response: await route.fetch() }), { times: 1 });
  await save.click();
  const { route, response } = await held.promise;
  expect(response.ok()).toBe(true);
  await box.fill(original);
  const before = await warns();
  await route.fulfill({ response });
  await expect(save).toBeEnabled();
  await expect(box).toHaveValue(original);
  expect(await drive.read("plan.txt")).toBe("sent\n");
  const after = await warns();
  await save.click();
  await expect(page.locator(".save-state")).toHaveText("Saved");
  expect(await drive.read("plan.txt")).toBe(original);
  const cleared = !await warns();
  expect({ before, after, cleared }).toEqual({ before: true, after: true, cleared: true });
});

test("ordinary typing back to the saved text neither keeps a draft nor warns on leave", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "plan.txt": "original\n" });
  await signIn();
  await page.goto(drive.url("plan.txt") + "?edit=1");
  const box = page.getByRole("textbox", { name: "Text of plan.txt" });
  await box.fill("draft\n");
  await expect.poll(() => draftTexts(page)).toEqual(["draft\n"]);
  await box.fill("original\n");
  await expect.poll(() => draftTexts(page)).toEqual([]);
  await expect(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
  expect(await page.evaluate(() => window.dispatchEvent(new Event("beforeunload", { cancelable: true })))).toBe(true);
});

for (const arrived of [false, true]) {
  test(`a late undo survives a failed reply when the write ${arrived ? "arrived" : "did not arrive"}`, async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 500 .*\/commits$/);
    const original = "original\n";
    const drive = await client.drive({ "plan.txt": original });
    await signIn();
    await page.goto(drive.url("plan.txt") + "?edit=1");
    const box = page.getByRole("textbox", { name: "Text of plan.txt" });
    await box.fill("sent\n");
    const save = page.getByRole("button", { name: "Save", exact: true });
    const held = Promise.withResolvers();
    await page.route(`**${drive.base}/commits`, async (route) => {
      if (arrived) expect((await route.fetch()).ok()).toBe(true);
      held.resolve(route);
    }, { times: 1 });
    await save.click();
    const pending = await held.promise;
    await box.fill(original);
    await pending.fulfill({ status: 500 });
    await expect(save).toBeEnabled();
    await expect(box).toHaveValue(original);
    expect(await drive.read("plan.txt")).toBe(arrived ? "sent\n" : original);
    await save.click();
    await expect(page.locator(".save-state")).toHaveText("Saved");
    expect(await drive.read("plan.txt")).toBe(original);
    expect(await draftTexts(page)).toEqual([]);
  });
}

for (const key of [false, true]) {
  test(`an unreadable newer revision cannot bypass a restored Undo's review by ${key ? "shortcut" : "button"}`,
    async ({ page, signIn, client, problems }) => {
      const drive = await client.drive({ "plan.txt": "original\n" });
      await signIn();
      await page.goto(drive.url("plan.txt") + "?edit=1");
      const box = page.getByRole("textbox", { name: "Text of plan.txt" });
      const save = page.getByRole("button", { name: "Save", exact: true });
      const held = Promise.withResolvers();
      await page.route(`**${drive.base}/commits`, async (route) => {
        const response = await route.fetch();
        expect(response.ok()).toBe(true);
        held.resolve({ route, response });
      }, { times: 1 });
      await box.fill("pending\n");
      await save.click();
      const { route, response } = await held.promise;
      const first = await drive.stat("plan.txt");
      expect(await drive.read("plan.txt")).toBe("pending\n");
      await box.fill("original\n");
      await page.reload();
      await route.fulfill({ response });
      await expect(box).toBeFocused();
      expect(await box.inputValue()).toBe("original\n");
      await expect(page.getByRole("button", { name: "Compare", exact: true })).toBeVisible();

      const newer = (url) => url.pathname === drive.base + "/manifest" && url.searchParams.get("id") === first.id
        && Number(url.searchParams.get("rev")) > first.rev;
      problems.allow(new RegExp(`status of 500 .*${drive.base}/manifest\\?id=${first.id}&rev=`));
      const missed = page.waitForResponse((event) => event.status() === 500 && newer(new URL(event.url())));
      await page.route(newer, (request) => request.fulfill({ status: 500 }), { times: 1 });
      await drive.write("plan.txt", "another writer\n");
      const other = await drive.stat("plan.txt");
      await (await missed).finished();
      await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
      await expect(box).toHaveValue("original\n");
      const writes = [];
      page.on("request", (request) => {
        if (request.method() === "POST" && new URL(request.url()).pathname === drive.base + "/commits") {
          writes.push(request.postDataJSON().ops[0].base);
        }
      });
      if (key) await box.press("ControlOrMeta+s");
      else await save.click();
      const compare = page.getByRole("dialog", { name: "Compare changes" });
      await expect.poll(async () => writes.length > 0 || await compare.isVisible()).toBe(true);
      expect(writes).toEqual([]);
      await expect(compare).toContainText("another writer");
      await expect(compare).toContainText("original");
      expect(await drive.read("plan.txt")).toBe("another writer\n");
      if (key) {
        await compare.getByRole("button", { name: "Use saved" }).click();
        await expect(box).toHaveValue("another writer\n");
        await page.locator(".toast").getByRole("button", { name: "Undo" }).click();
        await expect(box).toHaveValue("original\n");
        await expect(page.getByRole("button", { name: "Compare", exact: true })).toBeVisible();
        await save.click();
        await expect(compare).toContainText("another writer");
        expect(writes).toEqual([]);
      }
      await compare.getByRole("button", { name: "Use mine" }).click();
      await expect(page.locator(".save-state")).toHaveText("Saved");
      expect(writes).toEqual([other.rev]);
      expect(await drive.read("plan.txt")).toBe("original\n");
      await box.fill("one more\n");
      await save.click();
      await expect(page.locator(".save-state")).toHaveText("Saved");
      expect(await drive.read("plan.txt")).toBe("one more\n");
      expect(writes).toHaveLength(2);
    });
}
