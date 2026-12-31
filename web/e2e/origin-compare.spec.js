import { dialog, expect, link, test, toggleHistory } from "./helpers.js";

test.use({ seed: "empty" });

const source = "counts.csv";
const report = "summary.txt";
const compare = (page) => page.getByRole("button", { name: "See what changed" });
const request = (page) => dialog(page).getByRole("textbox", { name: "Refresh request" });
const copy = (page) => dialog(page).getByRole("button", { name: "Copy request" });

async function make(drive, input, path = report, options = {}) {
  const { id, rev } = await drive.stat(input);
  await drive.client.send("POST", drive.base + "/commits", {
    key: crypto.randomUUID(), reads: [{ id, rev }],
    ops: [{ kind: "put", path, ...options, content: { size: 1, inline: "MQ==" } }],
  });
  return { id, rev };
}

// Both entries have identical bytes and the same revision. Only their IDs tell them apart.
async function replace(drive, entry, to, text) {
  const bytes = Buffer.from(text);
  await drive.commit([
    { kind: "move", id: entry.id, base: entry.rev, to },
    { kind: "put", path: entry.path, content: { size: bytes.length, inline: bytes.toString("base64") } },
  ]);
  const moved = await drive.stat(to);
  const other = await drive.stat(entry.path);
  expect(other).toMatchObject({ rev: moved.rev, cid: moved.cid });
  expect(other.id).not.toBe(moved.id);
  return moved;
}

test("a source link follows the file even when identical bytes take its place while comparing", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [source]: "A,1\n" });
  const { id } = await make(drive, source);
  const { entry } = await drive.write(source, "A,2\n");
  await signIn();
  // Delay live updates so the dialog still has the old name when the link is used.
  await page.route(`**${drive.base}/changes?*`, () => {});
  await page.goto(drive.url(report));
  await compare(page).click();
  await expect(dialog(page).locator(".line.add .src")).toHaveText("A,2");
  const moved = await replace(drive, entry, "kept.csv", "A,2\n");
  await dialog(page).getByRole("link", { name: source }).click();
  await expect(page).toHaveURL(drive.url(moved.path));
  expect(await page.evaluate(() => history.state.editID)).toBe(id);
  await expect(page.locator(".file-body .sheet")).toContainText("2");
});

test("copying by keyboard uses the displayed report, moved source and only visible metadata", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [source]: "private row\n" });
  const { rev } = await make(drive, source);
  const moved = await replace(drive, await drive.stat(report), "orders/review.md", "1");
  const { entry } = await drive.write(source, "new private row\n");
  const latest = await replace(drive, entry, 'orders/"print"\u200D.csv', "new private row\n");
  await drive.write(source, "template");
  await signIn();
  const writes = [];
  await page.exposeFunction("recordCopy", (text) => writes.push(text));
  await page.addInitScript(() => {
    Object.defineProperty(navigator, "clipboard", { value: { writeText: (text) => window.recordCopy(text) } });
    document.execCommand = () => false;
  });
  await page.route(`**${drive.base}/inputs?*`, async (route) => {
    const response = await route.fetch();
    const data = await response.json();
    data.inputs[0].was = source;
    data.inputs.push({ id: "private", rev: 47, state: "gone", path: "", was: "hidden/path.txt" });
    await route.fulfill({ response, json: data });
  });
  await page.goto(drive.url(moved.path));
  await compare(page).press("Enter");
  const text = [`Recheck "orders/review.md" (revision ${moved.rev}).`,
    `"counts.csv" moved to "orders/\\"print\\"\\u200D.csv" and changed from revision ${rev} to ${latest.rev}.`,
    "1 source is unavailable."].join("\n");
  await expect(dialog(page).getByText("This source is unavailable.")).toBeVisible();
  await expect(request(page)).toHaveValue(text);
  await expect(request(page)).not.toBeEditable();
  expect(writes).toEqual([]);
  await copy(page).press("Enter");
  await expect(dialog(page).getByRole("status")).toHaveText("Copied");
  expect(writes).toEqual([text]);

  await page.evaluate(() => { navigator.clipboard.writeText = async () => { throw new Error("Blocked"); }; });
  await copy(page).press("Space");
  await expect(dialog(page).getByRole("status")).toContainText("manually");
  await expect(request(page)).toBeFocused();
  expect(await request(page).evaluate((el) => el.value.slice(el.selectionStart, el.selectionEnd))).toBe(text);
  expect(writes).toEqual([text]);
});

test("an open comparison follows later edits by ID", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [source]: "A,1\n" });
  const { rev } = await make(drive, source);
  const { entry } = await drive.write(source, "A,2\n");
  await signIn();
  await page.goto(drive.url(report));
  await compare(page).click();
  const added = dialog(page).locator(".line.add .src");
  await expect(added).toHaveText("A,2");
  await expect(request(page)).toHaveValue(new RegExp(`revision ${rev} to ${entry.rev}\\.$`));
  await page.evaluate(() => {
    const writeText = () => new Promise((_, reject) => { window.denyCopy = reject; });
    Object.defineProperty(navigator, "clipboard", { value: { writeText } });
  });
  await copy(page).press("Enter");
  await expect(copy(page)).toBeDisabled();
  const { entry: latest } = await drive.write(source, "A,3\n");
  await expect(added).toHaveText("A,3");
  await expect(dialog(page).locator(".line.del .src")).toHaveText("A,1");
  await expect(request(page)).toHaveValue(new RegExp(`revision ${rev} to ${latest.rev}\\.$`));
  await page.evaluate(() => {
    window.denyCopy(new Error("Blocked"));
    navigator.clipboard.writeText = (text) => { window.copied = text; };
  });
  await expect(dialog(page).getByRole("status")).toBeEmpty();
  await expect(request(page)).not.toBeFocused();
  await copy(page).press("Enter");
  expect(await page.evaluate(() => window.copied)).toBe(await request(page).inputValue());
  await drive.write(source, "A,1\n");
  await expect(dialog(page).getByText("Not changed")).toBeVisible();
  await expect(copy(page)).toHaveCount(0);
  await expect(request(page)).toHaveCount(0);
});

test("the request disappears on refresh and stays unavailable until retry succeeds", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ [source]: "A,1\n" });
  const { rev } = await make(drive, source);
  await drive.write(source, "A,2\n");
  await signIn();
  await page.goto(drive.url(report));
  await compare(page).click();
  await expect(copy(page)).toBeEnabled();
  const held = Promise.withResolvers(), release = Promise.withResolvers();
  problems.allow(/status of 403 .*\/inputs/);
  await page.route(`**${drive.base}/inputs?*`, async (route) => {
    held.resolve();
    await release.promise;
    await route.fulfill({ status: 403 });
  }, { times: 1 });
  const { entry: latest } = await drive.write(source, "A,3\n");
  try {
    await held.promise;
    await expect(request(page)).toHaveCount(0);
    await expect(copy(page)).toHaveCount(0);
  } finally {
    release.resolve();
  }
  await expect(dialog(page).getByRole("alert")).toBeVisible();
  await expect(copy(page)).toHaveCount(0);
  await dialog(page).getByRole("button", { name: "Try again" }).press("Enter");
  await expect(request(page)).toHaveValue(new RegExp(`revision ${rev} to ${latest.rev}\\.$`));
  await expect(copy(page)).toBeEnabled();
});

test("unchanged sources have no refresh request", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [source]: "A,1\n" });
  await make(drive, source);
  await signIn();
  await page.goto(drive.url(report));
  await toggleHistory(page);
  await page.getByRole("button", { name: "Made from counts.csv" }).press("Enter");
  await expect(dialog(page).getByText("Not changed")).toBeVisible();
  await expect(copy(page)).toHaveCount(0);
  await expect(request(page)).toHaveCount(0);
});

for (const width of [640, 1280]) test.describe(`comparison at ${width}px`, () => {
  test.use({ viewport: { width, height: 760 } });

  test("recorded and latest are the exact two versions of the moved input", async ({ page, client, signIn, problems }, info) => {
    const before = "station,count\nA,1\nB,5\n";
    const after = "station,count\nA,24\nB,5\n";
    const drive = await client.drive({ [source]: before });
    const { id, rev } = await make(drive, source);
    await drive.write(source, "station,count\nA,17\nB,5\n");
    await signIn();
    await page.route(`**${drive.base}/changes?*`, () => {});
    await page.goto(drive.url(report));
    await expect(compare(page)).toBeVisible();
    const { entry } = await drive.write(source, after);
    const latest = await replace(drive, entry, "Archive/December counts.csv", after);

    const reads = [];
    page.on("response", (reply) => {
      const url = new URL(reply.url());
      if (!url.pathname.startsWith(drive.base + "/files/")) return;
      const headers = reply.headers();
      reads.push([url.searchParams.get("id"), Number(url.searchParams.get("rev")), headers["bonito-id"], Number(headers["bonito-rev"])]);
    });
    if (width === 640) await compare(page).click();
    else await compare(page).press("Enter");
    const box = dialog(page);
    await expect(box.getByRole("link", { name: latest.path })).toBeVisible();
    await expect(box).toContainText(`Recorded v${rev} · Latest v${latest.rev}`);
    await expect(request(page)).toHaveValue(`Recheck "${report}" (revision ${(await drive.stat(report)).rev}).\n"${latest.path}" changed from revision ${rev} to ${latest.rev}.`);
    const exact = async () => {
      await expect(box.locator(".line.add .src")).toHaveText("A,24");
      expect(await box.locator(".line.del .src").allTextContents()).toEqual(["A,1\n"]);
      expect(await box.locator(".line.add .src").allTextContents()).toEqual(["A,24\n"]);
    };
    await exact();
    if (process.env.SHOTS) {
      problems.allow(/web-inspector:|Refused to apply a stylesheet/);
      await page.screenshot({ path: `${process.env.SHOTS}/${info.project.name}-${width}.png`, animations: "disabled" });
    }
    const modes = box.getByRole("group", { name: "View source versions" });
    for (const [name, text] of [["Recorded", before], ["Latest", after], ["Compare", null]]) {
      const button = modes.getByRole("button", { name, exact: true });
      if (width === 640) await button.click();
      else await button.press("Enter");
      await expect(button).toHaveAttribute("aria-pressed", "true");
      if (text) expect(await box.getByRole("region", { name: name + " version" }).textContent()).toBe(text);
      expect(await box.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
      expect(await box.locator(".inputs").evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
    }
    await exact();
    expect(reads.sort((a, b) => a[1] - b[1])).toEqual([[id, rev, id, rev], [id, latest.rev, id, latest.rev]]);
    await box.getByRole("button", { name: "Close", exact: true }).click();
    await expect(page).toHaveURL(drive.url(report));
    await expect(page.locator(".file-body .code")).toHaveText("1");
  });
});

test("a late recorded version cannot follow Back to the next report", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 844 });
  const drive = await client.drive({ [source]: "A,1\n", "other.csv": "B,2\n" });
  const first = await make(drive, source);
  await make(drive, "other.csv", "other.txt");
  await drive.write(source, "A,3\n");
  await drive.write("other.csv", "B,4\n");
  await signIn();
  await page.goto(drive.url());
  const held = Promise.withResolvers(), release = Promise.withResolvers(), done = Promise.withResolvers();
  await page.route((url) => url.pathname === drive.base + "/manifest" && url.searchParams.get("id") === first.id, async (route) => {
    const response = await route.fetch();
    held.resolve();
    await release.promise;
    done.resolve(route.fulfill({ response }));
  }, { times: 1 });
  try {
    await link(page, report).dblclick();
    await compare(page).click();
    await held.promise;
    await page.goBack();
    await expect(dialog(page)).toHaveCount(0);
    await link(page, "other.txt").dblclick();
    await compare(page).click();
    await expect(dialog(page).locator(".line.add .src")).toHaveText("B,4");
  } finally {
    release.resolve();
  }
  await done.promise;
  await expect(dialog(page).locator(".line.del .src")).toHaveText("B,2");
  await expect(dialog(page).locator(".line.add .src")).toHaveText("B,4");
});

test("a deleted source has no comparison even when the path is used again", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [source]: "A,1\n" });
  const { id, rev } = await make(drive, source);
  await drive.commit([{ kind: "delete", id, base: rev }]);
  const { entry } = await drive.write(source, "A,1\n");
  expect(entry.id).not.toBe(id);
  await signIn();
  await page.goto(drive.url(report));
  await compare(page).click();
  await expect(dialog(page).getByText("deleted", { exact: true })).toBeVisible();
  await expect(dialog(page).locator("a, .diff, .modes")).toHaveCount(0);
});

test("lost access to the recorded revision offers a retry without a path lookup", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ [source]: "A,1\n" });
  const { id, rev } = await make(drive, source);
  await drive.write(source, "A,2\n");
  await signIn();
  await page.goto(drive.url(report));
  await expect(compare(page)).toBeVisible();
  const paths = [];
  page.on("request", (req) => {
    const url = new URL(req.url());
    if (url.pathname.startsWith(drive.base + "/files/") || url.pathname === drive.base + "/stat") paths.push(url.searchParams.get("id"));
  });
  problems.allow(/status of 403 .*\/manifest/);
  await page.route((url) => url.pathname === drive.base + "/manifest" && url.searchParams.get("id") === id && url.searchParams.get("rev") === String(rev),
    (route) => route.fulfill({ status: 403, json: { error: { code: "forbidden", message: "This version is private." } } }), { times: 1 });
  await compare(page).click();
  await expect(dialog(page).getByRole("alert")).toContainText("This version is private.");
  await expect(copy(page)).toHaveCount(0);
  await expect(dialog(page).locator(".diff, .modes, [download]")).toHaveCount(0);
  expect(paths).toEqual([]);
  await dialog(page).getByRole("button", { name: "Try again" }).click();
  await expect(dialog(page).locator(".line.del .src")).toHaveText("A,1");
  expect(paths).toEqual([id, id]);
});

test("equal starts are partial and both downloads name the exact file and version", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const prefix = "unchanged row\n".repeat(41000);
  await drive.write(source, prefix + "A,1\n");
  const { id, rev } = await make(drive, source);
  const { entry } = await drive.write(source, prefix + "A,2\n");
  await signIn();
  await page.goto(drive.url(report));
  await expect(compare(page)).toBeVisible();
  const ranges = [];
  page.on("request", (req) => {
    if (req.url().includes(drive.base + "/files/")) ranges.push(req.headers().range);
  });
  await compare(page).click();
  const box = dialog(page);
  await expect(box).toContainText("Only the start of the file is compared.");
  await expect(box).not.toContainText("The text is the same");
  expect(ranges).toEqual(["bytes=0-524287", "bytes=0-524287"]);
  for (const [name, at, tail] of [["recorded", rev, "A,1\n"], ["latest", entry.rev, "A,2\n"]]) {
    const href = await box.getByRole("link", { name: "Download " + name }).getAttribute("href");
    expect(href).toBe(`${drive.base}/files/${source}?rev=${at}&download=1&id=${id}`);
    expect((await client.send("GET", href)).slice(-4)).toBe(tail);
  }
});

test("a source list with many changes reads only the chosen file", async ({ page, client, signIn }) => {
  const names = Array.from({ length: 12 }, (_, index) => `file-${index}.txt`);
  const drive = await client.drive(Object.fromEntries(names.map((name) => [name, name])));
  const reads = await Promise.all(names.map(async (name) => {
    const { id, rev } = await drive.stat(name);
    return { id, rev };
  }));
  await drive.client.send("POST", drive.base + "/commits", {
    key: crypto.randomUUID(), reads, ops: [{ kind: "put", path: report, content: { size: 1, inline: "MQ==" } }],
  });
  await drive.commit(names.map((path, i) => ({ kind: "put", path, base: reads[i].rev, content: { size: 1, inline: "Mg==" } })));
  await signIn();
  await page.route(`**${drive.base}/changes?*`, () => {});
  await page.goto(drive.url(report));
  const asked = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname === drive.base + "/manifest") asked.push(url.searchParams.get("id"));
  });
  await compare(page).click();
  const all = dialog(page).getByRole("listitem");
  await expect(all).toHaveCount(names.length);
  await drive.write(names[7], "newest");
  const chosen = all.filter({ hasText: names[7] });
  const [file, button] = await Promise.all([chosen.getByRole("link"), chosen.getByRole("button")].map((part) => part.boundingBox()));
  expect(button.y).toBeLessThan(file.y + file.height);
  await chosen.getByRole("button", { name: "Compare versions" }).click();
  await expect(chosen.locator(".line.del .src")).toHaveText(names[7]);
  await expect(chosen.locator(".line.add .src")).toHaveText("newest");
  await expect(chosen.getByRole("button", { name: "Hide comparison" })).toBeInViewport();
  await expect(request(page)).toHaveValue(/"file-7.txt" changed from revision \d+ to \d+\.\n11 other sources also changed\.$/);
  expect(asked).toEqual([reads[7].id]);
});

test("a source lookup denied before the notice can be retried", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ [source]: "A,1\n" });
  await make(drive, source);
  await drive.write(source, "A,2\n");
  await signIn();
  problems.allow(/status of 403 .*\/inputs/);
  await page.route(`**${drive.base}/inputs?*`, (route) => route.fulfill({ status: 403 }), { times: 1 });
  await page.goto(drive.url(report));
  const body = page.locator(".file-body");
  await expect(body).toContainText("Could not check the sources for this version.");
  await expect(compare(page)).toHaveCount(0);
  await body.getByRole("button", { name: "Try again" }).click();
  await compare(page).click();
  await expect(dialog(page).locator(".line.add .src")).toHaveText("A,2");
});

test("restoring a report with two possible writers closes the old comparison", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [source]: "A,1", "other.csv": "B,2" });
  await make(drive, source);
  const first = await drive.stat(report);
  const { entry } = await drive.write(report, "Different");
  await make(drive, "other.csv", report, { base: entry.rev, mod_time: first.mod_time });
  await drive.write("other.csv", "B,3");
  await signIn();
  await page.goto(drive.url(report));
  await compare(page).click();
  await expect(dialog(page).locator(".line.add .src")).toHaveText("B,3");
  const { entry: later } = await drive.write(report, "Changed");
  await drive.commit([{ kind: "restore", id: first.id, base: later.rev, restore_rev: first.rev }]);
  await expect(dialog(page)).toHaveCount(0);
  await expect(page.locator(".file-body .notice.warn")).toContainText("source files for this restored version are unknown");
  await expect(compare(page)).toHaveCount(0);
});

test("hidden and mismatched sources never become file links or comparisons", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [source]: "A,1", "other.csv": "A,1" });
  await make(drive, source);
  const other = await drive.stat("other.csv");
  await drive.write(source, "A,2");
  await signIn();
  await page.route(`**${drive.base}/inputs?*`, async (route) => {
    const response = await route.fetch();
    const data = await response.json();
    const [input] = data.inputs;
    data.inputs = [{ ...input, state: "gone", path: "", now: undefined }, { ...input, id: other.id }];
    await route.fulfill({ response, json: data });
  });
  await page.goto(drive.url(report));
  await expect(page.locator(".file-body .notice.warn")).toContainText("unavailable");
  await compare(page).click();
  const box = dialog(page);
  await expect(box.getByText("This source is unavailable.")).toHaveCount(2);
  await expect(copy(page)).toHaveCount(0);
  await expect(box).not.toContainText("deleted");
  await expect(box.locator("a, .diff, .modes")).toHaveCount(0);
});

test("non-text versions keep their sizes and exact downloads", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "scan.bin": "\u0000a" });
  const { id, rev } = await make(drive, "scan.bin");
  const { entry } = await drive.write("scan.bin", "\u0000bc");
  await signIn();
  await page.goto(drive.url(report));
  await compare(page).click();
  const box = dialog(page);
  await expect(box).toContainText("Not a text file. The size went from 2 bytes to 3 bytes.");
  await expect(box.locator(".diff, .modes")).toHaveCount(0);
  for (const [label, at] of [["recorded", rev], ["latest", entry.rev]]) {
    await expect(box.getByRole("link", { name: "Download " + label })).toHaveAttribute("href", `${drive.base}/files/scan.bin?rev=${at}&download=1&id=${id}`);
  }
});

for (const wrong of ["id", "revision"]) test(`a response with the wrong source ${wrong} never becomes a comparison`, async ({ page, client, signIn }) => {
  const drive = await client.drive({ [source]: "A,1\n", "other.csv": "B,9\n" });
  const { id, rev } = await make(drive, source);
  const other = await drive.stat("other.csv");
  await drive.write(source, "A,2\n");
  await signIn();
  await page.goto(drive.url(report));
  await expect(compare(page)).toBeVisible();
  const body = await client.send("GET", drive.base + "/files/other.csv");
  await page.route((url) => url.pathname === drive.base + "/files/" + source && url.searchParams.get("id") === id && url.searchParams.get("rev") === String(rev),
    (route) => route.fulfill({ body, headers: { "Bonito-Id": wrong === "id" ? other.id : id, "Bonito-Rev": String(wrong === "revision" ? rev + 1 : rev) } }), { times: 1 });
  await compare(page).click();
  const box = dialog(page);
  await expect(box.getByRole("alert")).toContainText("Could not compare");
  await expect(box.locator(".diff, .modes, [download]")).toHaveCount(0);
  await box.getByRole("button", { name: "Try again" }).click();
  await expect(box.locator(".line.del .src")).toHaveText("A,1");
  await expect(box.locator(".line.add .src")).toHaveText("A,2");
});

test("a lookup for another report cannot replace the selected report's inputs", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [source]: "A,1", "other.csv": "B,1" });
  await make(drive, "other.csv", "other.txt");
  await make(drive, source);
  await drive.write(source, "A,2");
  await drive.write("other.csv", "B,2");
  const other = await drive.stat("other.txt");
  await signIn();
  await page.goto(drive.url(report));
  await expect(compare(page)).toBeVisible();
  const mismatch = await client.send("GET", drive.base + "/inputs?id=" + other.id + "&rev=" + other.rev);
  await page.route(`**${drive.base}/inputs?*`, (route) => route.fulfill({ json: mismatch }), { times: 1 });
  await compare(page).click();
  const box = dialog(page);
  await expect(box.getByRole("alert")).toContainText("different file or version");
  await expect(box.locator("a, .diff, .modes")).toHaveCount(0);
  await box.getByRole("button", { name: "Try again" }).click();
  await expect(box.locator(".line.del .src")).toHaveText("A,1");
  await expect(box.locator(".line.add .src")).toHaveText("A,2");
});
