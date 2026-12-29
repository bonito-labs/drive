import { expect, link, row, test, toast } from "./helpers.js";

test("a drop cannot move a file into a different folder that took the target's name", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "notes.txt": "here", "Work/original.txt": "first", "Other/keep.txt": "second" });
  const target = await drive.stat("Work");
  const other = await drive.stat("Other");
  await signIn();
  await page.goto(drive.url());
  problems.allow(/status of 409 .*commits/);
  const commits = `**${drive.base}/commits`;
  await page.route(commits, async (route) => {
    await drive.commit([
      { kind: "move", id: target.id, base: target.rev, to: "Former" },
      { kind: "move", id: other.id, base: other.rev, to: "Work" },
    ]);
    await route.continue();
  }, { times: 1 });

  const [answer] = await Promise.all([page.waitForResponse(commits), row(page, "notes.txt").dragTo(row(page, "Work"))]);
  expect(await drive.paths()).toEqual(["Former/", "Former/original.txt", "Work/", "Work/keep.txt", "notes.txt"]);
  expect(answer.request().postDataJSON().ops[0]).toMatchObject({ kind: "move", to: "Work/notes.txt", folder: target.id });
  expect(answer.status()).toBe(409);
  await expect(toast(page, "renamed, moved or deleted")).toBeVisible();
  await expect(link(page, "notes.txt")).toBeVisible();
  expect((await drive.stat("Former")).id).toBe(target.id);
  expect((await drive.stat("Work")).id).toBe(other.id);
  expect(await drive.read("Work/keep.txt")).toBe("second");
  expect(await drive.read("notes.txt")).toBe("here");
});

for (const [label, from, folder, lookups] of [
  ["drive", "Work", "", 0],
  ["parent", "Work/Plans", "Work", 0],
  ["ancestor", "Work/Plans/Today", "Work", 1],
]) {
  test(`dropping a file on the ${label} breadcrumb uses its folder ID`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ [`${from}/notes.txt`]: "here" });
    const id = folder ? (await drive.stat(folder)).id : "root";
    const to = folder ? `${folder}/notes.txt` : "notes.txt";
    await signIn();
    let reads = 0;
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname === drive.base + "/stat" && (url.searchParams.get("path") === folder || url.searchParams.get("id") === id)) reads++;
    });
    await page.goto(drive.url(from));
    const crumbs = page.getByRole("navigation", { name: "Location" });
    const target = crumbs.getByRole("link", { name: folder || drive.name, exact: true });
    await expect(target).toBeVisible();
    expect(reads).toBe(0);
    const [answer] = await Promise.all([
      page.waitForResponse(`**${drive.base}/commits`),
      row(page, "notes.txt").dragTo(target),
    ]);
    expect(reads).toBe(lookups);
    expect(answer.request().postDataJSON().ops[0]).toMatchObject({ kind: "move", to, folder: id });
    await expect(link(page, "notes.txt")).toHaveCount(0);
    expect(await drive.read(to)).toBe("here");
  });
}

test("a folder replaced under a held pointer cannot take the drop", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "Work/": "", "notes.txt": "here" });
  const { id, rev } = await drive.stat("Work");
  problems.allow(/status of 409 .*commits/);
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "notes.txt")).toBeVisible();
  const target = row(page, "Work");
  const source = await row(page, "notes.txt").boundingBox();
  const box = await target.boundingBox();
  const x = source.x + source.width / 2;
  const y = box.y + box.height / 2;
  await page.mouse.move(x, source.y + source.height / 2);
  await page.mouse.down();
  try {
    await page.mouse.move(x, y, { steps: 8 });
    await page.mouse.move(x + 2, y);
    await expect(target).toHaveClass(/\bdrop\b/);
    await drive.commit([{ kind: "move", id, base: rev, to: "Yesterday" }, { kind: "mkdir", path: "Work" }]);
    await expect(link(page, "Yesterday")).toBeVisible();
    expect((await target.boundingBox()).y).toBe(box.y);
    await page.mouse.move(x + 4, y);
    await page.mouse.move(x + 8, y);
  } finally {
    await page.mouse.up();
  }
  await expect(toast(page, /renamed|moved|deleted|changed/i)).toBeVisible();
  expect(await drive.paths()).toEqual(["Work/", "Yesterday/", "notes.txt"]);
  expect(await drive.read("notes.txt")).toBe("here");
});
