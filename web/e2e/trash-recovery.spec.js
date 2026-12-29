import { expect, test, toast } from "./helpers.js";

const grid = (page) => page.getByRole("grid", { name: "Deleted files and folders" });
const rows = (page) => grid(page).getByRole("row");
const putBack = (page) => page.getByRole("button", { name: "Put back", exact: true });
const resumeButton = (page) => page.getByRole("button", { name: "Put back remaining", exact: true });

test("a late restore receipt leaves a newer deletion of the same file visible", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "original" });
  const first = await remove(drive, "plan.txt");
  await signIn();
  await page.goto(drive.url("", "trash"));
  await rows(page).filter({ hasText: "plan.txt" }).click();
  await expect(page.locator(".code")).toHaveText("original");
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await page.route(`**${drive.base}/commits`, async (route) => {
    const response = await route.fetch();
    await held;
    await route.fulfill({ response });
  });
  await putBack(page).click();
  try {
    await expect(page.getByRole("heading", { name: "The trash is empty" })).toBeVisible();
    await drive.write("plan.txt", "revised");
    const next = await remove(drive, "plan.txt");
    expect(next.id).toBe(first.id);
    expect(next.rev).toBeGreaterThan(first.rev);
    await expect(rows(page).filter({ hasText: "plan.txt" })).toHaveCount(1);
  } finally {
    release();
  }
  await expect(toast(page, "Put back plan.txt.")).toBeVisible();
  await expect(rows(page).filter({ hasText: "plan.txt" })).toHaveCount(1, { timeout: 2500 });
  await rows(page).filter({ hasText: "plan.txt" }).click();
  await expect(page.locator(".code")).toHaveText("revised");
});

async function remove(drive, path) {
  const { id, rev, kind } = await drive.stat(path);
  const base = kind === "folder" ? (await drive.client.send("GET", drive.base)).seq : rev;
  return (await drive.commit([{ kind: "delete", id, path, base }])).results[0].entry;
}

test("a new selection can be put back without changing which deletions a retry covers", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 500 .*\/commits/);
  const drive = await client.drive({ "a.txt": "first", "b.txt": "second", "c.txt": "third" });
  const a = await remove(drive, "a.txt");
  const b = await remove(drive, "b.txt");
  await remove(drive, "c.txt");
  const attempts = [];
  await page.route(`**${drive.base}/commits`, (route) => {
    attempts.push(route.request().postDataJSON().ops.map(({ id, base }) => [id, base]));
    if (attempts.length === 1) {
      return route.fulfill({ status: 500, json: { error: { code: "internal", message: "Interrupted." } } });
    }
    return route.continue();
  });
  await signIn();
  await page.goto(drive.url("", "trash"));
  const toggle = (name) => rows(page).filter({ hasText: name }).click({ modifiers: ["ControlOrMeta"] });
  await toggle("a.txt");
  await toggle("b.txt");
  await putBack(page).click();
  await expect(page.getByRole("heading", { name: "Put back paused" })).toBeVisible();

  // The new selection has the same size but includes a different file.
  await toggle("a.txt");
  await toggle("c.txt");
  await expect(page.getByText("2 items selected")).toBeVisible();
  await expect(putBack(page)).toBeVisible();
  await resumeButton(page).click();
  await expect(resumeButton(page)).toHaveCount(0);
  const original = [[b.id, b.rev], [a.id, a.rev]];
  expect(attempts).toEqual([original, original]);
  expect(await drive.paths()).toEqual(["a.txt", "b.txt"]);
  await expect(rows(page).filter({ hasText: "c.txt" })).toHaveCount(1);
});

async function createBulk(drive, count, prefix = "bulk") {
  const content = { size: 1, inline: Buffer.from("b").toString("base64") };
  const created = [];
  for (let at = 0; at < count; at += 1000) {
    const ops = Array.from({ length: Math.min(1000, count - at) }, (_, i) => ({
      kind: "put",
      path: `${prefix}-${String(at + i).padStart(4, "0")}.txt`,
      content,
    }));
    created.push(...(await drive.commit(ops)).results.map(({ entry }) => entry));
  }
  const ops = created.map((entry) => ({ kind: "delete", id: entry.id, path: entry.path, base: entry.rev }));
  await drive.client.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), deletes: "meant", ops });
}

for (const width of [1280, 640]) {
  test(`partially completed restore with reused parent path and collision resumes safely at ${width}px`, async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 500 .*\/commits/, /status of 409 .*\/commits/, /status of 404 .*\/stat\?/);
    test.setTimeout(60_000);

    const drive = await client.drive({
      "Projects/readme.txt": "Original readme bytes",
      "Projects/spec.txt": "Original spec bytes",
      "Projects/sub/deep.txt": "Deep nested bytes",
      "shared.txt": "Original shared bytes",
    });

    const projectsOriginal = await drive.stat("Projects");
    const readmeOriginal = await drive.stat("Projects/readme.txt");
    const subOriginal = await drive.stat("Projects/sub");

    // Delete children separately first, then bulk files, then Projects last so Batch 1 takes Projects + 999 bulk files
    // and Batch 2 holds the remaining children and colliding shared.txt.
    const deepDeleted = await remove(drive, "Projects/sub/deep.txt");
    const specDeleted = await remove(drive, "Projects/spec.txt");
    const sharedDeleted = await remove(drive, "shared.txt");
    await createBulk(drive, 999);
    await remove(drive, "Projects");

    // Colleague reuses the old folder path and creates an ordinary collision on shared.txt.
    await drive.write("Projects/colleague.txt", "Colleague project file");
    const colleagueFolder = await drive.stat("Projects");
    await drive.write("shared.txt", "Colleague shared file");

    await page.setViewportSize({ width, height: 720 });
    await signIn();
    await page.goto(drive.url("", "trash"));
    await expect(grid(page)).toHaveAttribute("aria-rowcount", "1004");

    let failSecondRestore = true;
    await page.route(`**${drive.base}/commits`, async (route) => {
      const body = route.request().postDataJSON();
      if (body.ops[0]?.kind === "restore" && body.ops.length < 1000 && failSecondRestore) {
        return route.fulfill({ status: 500, json: { error: { code: "internal", message: "Connection interrupted during restore." } } });
      }
      await route.continue();
    });

    await grid(page).focus();
    await page.keyboard.press("ControlOrMeta+a");
    await expect(page.getByText("1,003 items selected")).toBeVisible();
    if (width === 640) {
      await grid(page).getByRole("row", { selected: true }).first().click({ button: "right" });
      await page.getByRole("menuitem", { name: "Put back", exact: true }).click();
    } else {
      await putBack(page).click();
    }

    const recovery = page.locator("main");
    await expect(resumeButton(page)).toHaveCount(1);
    await expect(resumeButton(page)).toBeVisible();
    await expect(recovery.getByText(/Put back 1,000 of 1,003 items/)).toBeVisible();
    await expect(resumeButton(page)).toBeInViewport({ ratio: 1 });
    await expect(recovery.getByText("And 995 more")).toBeVisible();
    await expect(recovery.getByText(/3 items still in the trash/)).toBeVisible();
    await expect(recovery.getByText(/Connection interrupted during restore/)).toBeVisible();
    await expect(toast(page, "Put back 1,000 of 1,003 items.").getByRole("button", { name: "Undo" })).toBeVisible();

    expect(await recovery.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);

    // Real settlement check before resume: Batch 1 restored Projects as Projects 2; remaining 3 stay in Trash.
    await expect(grid(page)).toHaveAttribute("aria-rowcount", "4");
    expect((await drive.stat("Projects 2")).id).toBe(projectsOriginal.id);
    expect(await drive.read("Projects 2/readme.txt")).toBe("Original readme bytes");
    expect(await drive.read("Projects/colleague.txt")).toBe("Colleague project file");
    expect(await drive.read("shared.txt")).toBe("Colleague shared file");

    // Resume safely after interruption clears.
    failSecondRestore = false;
    await resumeButton(page).click();

    await expect(page.getByRole("heading", { name: "The trash is empty" })).toBeVisible();
    await expect(resumeButton(page)).toHaveCount(0);

    // Verify IDs, parent linkage, bytes, and colleague work.
    expect((await drive.stat("Projects")).id).toBe(colleagueFolder.id);
    expect(await drive.read("Projects/colleague.txt")).toBe("Colleague project file");
    expect(await drive.read("shared.txt")).toBe("Colleague shared file");

    expect((await drive.stat("Projects 2")).id).toBe(projectsOriginal.id);
    expect(await drive.stat("Projects 2/readme.txt")).toMatchObject({ id: readmeOriginal.id, parent: projectsOriginal.id });
    expect(await drive.read("Projects 2/readme.txt")).toBe("Original readme bytes");
    expect(await drive.stat("Projects 2/spec.txt")).toMatchObject({ id: specDeleted.id, parent: projectsOriginal.id });
    expect(await drive.read("Projects 2/spec.txt")).toBe("Original spec bytes");
    expect(await drive.stat("Projects 2/sub")).toMatchObject({ id: subOriginal.id, parent: projectsOriginal.id });
    expect(await drive.stat("Projects 2/sub/deep.txt")).toMatchObject({ id: deepDeleted.id, parent: subOriginal.id });
    expect(await drive.read("Projects 2/sub/deep.txt")).toBe("Deep nested bytes");
    expect((await drive.stat("shared 2.txt")).id).toBe(sharedDeleted.id);
    expect(await drive.read("shared 2.txt")).toBe("Original shared bytes");

    // Undo on the resumed batch only moves the 3 resumed items back to trash, preserving Projects 2 and colleague files.
    const resumedToast = toast(page, "Put back 3 items.");
    await expect(resumedToast).toBeVisible();
    await resumedToast.getByRole("button", { name: "Undo" }).click();
    await expect(grid(page)).toHaveAttribute("aria-rowcount", "4");
    expect(await drive.read("Projects 2/readme.txt")).toBe("Original readme bytes");
    expect(await drive.read("Projects/colleague.txt")).toBe("Colleague project file");
    expect(await drive.read("shared.txt")).toBe("Colleague shared file");
  });
}

test("child resumes into already-restored parent even when a colleague placed a file at the old folder path", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 500 .*\/commits/, /status of 409 .*\/commits/, /status of 404 .*\/stat\?/);
  test.setTimeout(60_000);

  const drive = await client.drive({
    "Projects/readme.txt": "Readme bytes",
    "Projects/spec.txt": "Spec bytes",
  });
  const projectsOriginal = await drive.stat("Projects");
  const specDeleted = await remove(drive, "Projects/spec.txt");
  await createBulk(drive, 999);
  await remove(drive, "Projects");

  // Colleague puts a FILE (not a folder) at the old "Projects" path.
  await drive.write("Projects", "Colleague file at Projects");

  await signIn();
  await page.goto(drive.url("", "trash"));
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "1002");

  let failSecond = true;
  await page.route(`**${drive.base}/commits`, async (route) => {
    const body = route.request().postDataJSON();
    if (body.ops[0]?.kind === "restore" && body.ops.length < 1000 && failSecond) {
      return route.fulfill({ status: 500, json: { error: { code: "internal", message: "Interrupted." } } });
    }
    await route.continue();
  });

  await grid(page).focus();
  await page.keyboard.press("ControlOrMeta+a");
  await putBack(page).click();

  await expect(resumeButton(page)).toBeVisible();
  expect((await drive.stat("Projects 2")).id).toBe(projectsOriginal.id);

  failSecond = false;
  await resumeButton(page).click();
  await expect(page.getByRole("heading", { name: "The trash is empty" })).toBeVisible();

  expect(await drive.read("Projects")).toBe("Colleague file at Projects");
  expect(await drive.stat("Projects 2/spec.txt")).toMatchObject({ id: specDeleted.id, parent: projectsOriginal.id });
  expect(await drive.read("Projects 2/spec.txt")).toBe("Spec bytes");
  expect(await drive.read("Projects 2/readme.txt")).toBe("Readme bytes");
});

test("blocked children stay in recovery beside an independent file until their parent is put back", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits/, /status of 404 .*\/stat\?/);

  const drive = await client.drive({
    "alpha/one.txt": "One bytes",
    "alpha/two.txt": "Two bytes",
    "solo.txt": "Solo bytes",
  });
  const alphaOriginal = await drive.stat("alpha");
  const oneDeleted = await remove(drive, "alpha/one.txt");
  const twoDeleted = await remove(drive, "alpha/two.txt");
  await remove(drive, "alpha");
  const soloDeleted = await remove(drive, "solo.txt");

  // Colleague reuses "alpha".
  await drive.write("alpha/colleague.txt", "Colleague alpha");

  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  await page.goto(drive.url("", "trash"));
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "5");

  // Select solo.txt + alpha/two.txt + alpha/one.txt (leaving out alpha).
  const mod = process.platform === "darwin" ? "Meta" : "Control";
  await rows(page).filter({ hasText: "solo.txt" }).click({ modifiers: [mod] });
  await rows(page).filter({ hasText: "two.txt" }).click({ modifiers: [mod] });
  await rows(page).filter({ hasText: "one.txt" }).click({ modifiers: [mod] });
  await rows(page).filter({ hasText: "solo.txt" }).click({ button: "right" });
  await page.getByRole("menuitem", { name: "Put back", exact: true }).click();

  const main = page.locator("main");
  await expect(resumeButton(page)).toBeVisible();
  await expect(main.getByText(/Put back 1 of 3 items/)).toBeVisible();
  await expect(main.getByText(/2 items still in the trash/)).toBeVisible();
  await expect(main.getByText(/original deleted folder/)).toBeVisible();
  expect(await main.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  expect((await drive.stat("solo.txt")).id).toBe(soloDeleted.id);

  // User puts back the missing parent folder "alpha" first (collides -> "alpha 2"), then clicks Put back remaining.
  await rows(page).filter({ hasNotText: "one.txt" }).filter({ hasNotText: "two.txt" }).filter({ hasText: "alpha" }).click({ button: "right" });
  await page.getByRole("menuitem", { name: "Put back", exact: true }).click();
  await expect(toast(page, /Put back alpha 2\./)).toBeVisible();

  await resumeButton(page).click();
  await expect(page.getByRole("heading", { name: "The trash is empty" })).toBeVisible();

  expect(await drive.read("alpha/colleague.txt")).toBe("Colleague alpha");
  expect((await drive.stat("alpha 2")).id).toBe(alphaOriginal.id);
  expect(await drive.stat("alpha 2/one.txt")).toMatchObject({ id: oneDeleted.id, parent: alphaOriginal.id });
  expect(await drive.read("alpha 2/one.txt")).toBe("One bytes");
  expect(await drive.stat("alpha 2/two.txt")).toMatchObject({ id: twoDeleted.id, parent: alphaOriginal.id });
  expect(await drive.read("alpha 2/two.txt")).toBe("Two bytes");
});
