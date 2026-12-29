import { expect, test, toast } from "./helpers.js";

const last = "old/november/last note.txt";
const january = (i) => `old/january/${String(i).padStart(3, "0")}.txt`;
const button = (page, name) => page.getByRole("button", { name, exact: true });
const search = (page) => page.getByRole("searchbox", { name: "Search file paths" });
const paths = (page) => page.getByRole("list", { name: "What would be deleted" }).getByRole("listitem");
const files = async (drive) => (await drive.paths()).filter((path) => !path.endsWith("/")).sort();

async function heldFolder(client, count) {
  const names = [...Array.from({ length: count - 1 }, (_, i) => january(i)), last];
  // A device may discard its own recent scratch files. Copies of existing files count toward the hold.
  const drive = await client.drive({ "outside.txt": "before" });
  const content = { size: 6, inline: Buffer.from("before").toString("base64") };
  await drive.commit(names.map((path) => ({ kind: "put", path, content })));
  const { seq } = await client.send("GET", drive.base);
  await expect(client.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), deletes: "hold", ops: [{ kind: "delete", path: "old", base: seq }],
  })).rejects.toThrow(/held/);
  return { drive, names, seq };
}

test("searching and paging a held folder leave the whole decision bound to what was reviewed", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409/);
  const { drive } = await heldFolder(client, 613);
  await drive.write(january(611), "edited before review");
  await signIn();
  const writes = [];
  const detail = /\/holds\/hold_/;
  const read = () => page.waitForResponse((r) => detail.test(r.url()) && r.request().method() === "GET");
  page.on("request", (r) => {
    if (r.url().startsWith(client.url + drive.base) && r.method() !== "GET") writes.push(r);
  });
  const opened = read();
  await page.goto(drive.url("", "needs"));
  const { mark } = await (await opened).json();
  await expect(page.getByRole("heading", { name: "Delete 612 files" })).toBeVisible();
  await expect(search(page)).toBeVisible();
  await expect(paths(page)).toHaveCount(50);
  await expect(paths(page).first()).toHaveText(january(0));
  const folders = page.getByRole("list", { name: "Folders" }).getByRole("listitem");
  await expect(folders.filter({ hasText: "old/january" })).toContainText("611 files");
  await expect(folders.filter({ hasText: "old/november" })).toContainText("1 file");
  await expect(page.getByText(/1 file will be kept/)).toBeVisible();
  await button(page, "Next").press("Enter");
  await expect(paths(page).first()).toHaveText(january(50));
  await button(page, "Previous").press("Space");
  await expect(paths(page).first()).toHaveText(january(0));
  await search(page).fill("NOVEMBER/last note");
  await expect(paths(page)).toHaveCount(1);
  await expect(paths(page)).toHaveText([last]);
  await expect(page.getByText("Your choice applies to all 612 files.")).toBeVisible();
  expect(writes).toHaveLength(0);

  await drive.write(january(610), "edited during review");
  const gate = Promise.withResolvers();
  await page.route(detail, async (route) => {
    if (route.request().method() === "GET") await gate.promise;
    await route.continue();
  });
  const refreshed = read();
  const approve = button(page, "Delete all 612");
  try {
    await approve.click();
    await expect(page.locator("main")).toContainText("This changed while you were looking.");
    await expect(approve).toBeDisabled();
    expect(writes.map((r) => r.postDataJSON())).toEqual([{ approve: true, mark }]);
    expect(await files(drive)).toHaveLength(614);
  } finally {
    gate.resolve();
  }
  const { mark: fresh } = await (await refreshed).json();
  expect(fresh).not.toBe(mark);
  await expect(search(page)).toHaveValue("");
  await expect(page.getByText(/2 files will be kept/)).toBeVisible();
  await search(page).fill("November");
  await expect(paths(page)).toHaveText([last]);
  await button(page, "Delete all 611").click();
  await expect(toast(page, "Deleted.")).toBeVisible();
  expect(writes.map((r) => r.postDataJSON())).toEqual([{ approve: true, mark }, { approve: true, mark: fresh }]);
  expect(await files(drive)).toEqual([january(610), january(611), "outside.txt"]);
  expect(await drive.read(january(610))).toBe("edited during review");
  expect(await drive.read(january(611))).toBe("edited before review");
});

test("a narrow window can inspect the last of 501 paths and keep every file", async ({ page, client, signIn }) => {
  const { drive, names } = await heldFolder(client, 501);
  await page.setViewportSize({ width: 640, height: 760 });
  await signIn();
  await page.goto(drive.url("", "needs"));
  await page.getByRole("row", { name: /Delete 501 files/ }).click();
  await expect(search(page)).toBeInViewport({ ratio: 1 });
  await search(page).fill("last note");
  await expect(paths(page)).toHaveText([last]);
  await expect(button(page, "Delete all 501")).toBeInViewport({ ratio: 1 });
  await expect(button(page, "Keep the files")).toBeInViewport({ ratio: 1 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(640);
  await button(page, "Keep the files").click();
  await expect(toast(page, "The files are kept.")).toBeVisible();
  expect(await files(drive)).toEqual([...names, "outside.txt"].sort());
});

test("a held folder can have nothing left to delete after all its files change", async ({ page, client, signIn }) => {
  const { drive, names, seq } = await heldFolder(client, 21);
  const content = { size: 3, inline: Buffer.from("new").toString("base64") };
  await drive.commit(names.map((path) => ({ kind: "put", path, base: seq, content })));
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByText("No files will be deleted.")).toBeVisible();
  await expect(page.getByText(/21 files will be kept/)).toBeVisible();
  await expect(page.getByRole("button", { name: /^(Delete them|Delete all .*|Allow all)$/ })).toHaveCount(0);
  await button(page, "Keep the files").click();
  await expect(toast(page, "The files are kept.")).toBeVisible();
  expect(await files(drive)).toEqual([...names, "outside.txt"].sort());
});
