import { expect, test } from "./helpers.js";

const folders = (page) => page.getByRole("list", { name: "Folders" });
const search = (page) => page.getByRole("searchbox", { name: "Search file paths" });

async function pending(client, paths) {
  const drive = await client.drive({ "outside.txt": "before" });
  const content = { size: 6, inline: Buffer.from("before").toString("base64") };
  await drive.commit(paths.map((path) => ({ kind: "put", path, content })));
  const { seq } = await client.send("GET", drive.base);
  await expect(client.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), deletes: "hold", ops: [{ kind: "delete", path: "archive", base: seq }],
  })).rejects.toThrow(/held/);
  return drive;
}

test("a small first folder cannot hide the largest pending deletion", async ({ page, client, signIn }) => {
  const small = Array.from("abcdef", (letter) => `archive/${letter}/note.txt`);
  const big = Array.from({ length: 506 }, (_, i) => `archive/photos/${i}.txt`);
  const drive = await pending(client, [...small, ...big]);
  await drive.write(big[0], "changed while waiting");
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByRole("heading", { name: "Delete 511 files" })).toBeVisible();
  const rows = folders(page).getByRole("listitem");
  await expect(rows.first()).toContainText("archive/photos");
  await expect(rows.first()).toContainText("505 files");
  await expect(page.getByText("511 files in 7 folders")).toBeVisible();
  await expect(folders(page)).toContainText("2 files in 2 other folders");
  await expect(page.getByText(/1 file will be kept/)).toBeVisible();
  await search(page).fill("archive/f/");
  await expect(folders(page)).toContainText("archive/f");
  await expect(page.getByTitle("archive/f/note.txt", { exact: true })).toBeVisible();
  await search(page).press("Escape");
  await expect(rows.first()).toContainText("archive/photos");
  await expect(page.getByRole("button", { name: "Delete all 511" })).toBeEnabled();
});

// The server caps paths at 100,000. Use a real hold and replace only its preview.
for (const exact of [true, false]) {
  test(`a capped review distinguishes all files from listed paths ${exact ? "with" : "without"} server totals`, async ({ page, client, signIn }) => {
    const drive = await pending(client, Array.from({ length: 21 }, (_, i) => `archive/notes/${i}.txt`));
    const base = `${drive.base}/holds`;
    const { holds: [hold] } = await client.send("GET", base);
    const detail = await client.send("GET", `${base}/${hold.id}`);
    hold.files = detail.hold.files = detail.would.files = 100_011;
    detail.goes = Array.from({ length: 100_000 }, (_, i) =>
      `archive/${i < 99_995 ? "notes" : "photos"}/${String(i).padStart(6, "0")}.txt`);
    if (exact) detail.folders = { count: 4, top: [{ path: "archive/notes", files: 99_995 }, { path: "archive/photos", files: 8 }] };
    await page.route(client.url + base, (route) => route.fulfill({ json: { holds: [hold] } }));
    await page.route(`${client.url}${base}/${hold.id}`, (route) => route.fulfill({ json: detail }));
    await page.setViewportSize({ width: 640, height: 760 });
    await signIn();
    await page.goto(drive.url("", "needs"));
    await page.getByRole("row", { name: /Delete 100,011 files/ }).click();
    await expect(page.getByText("Only 100,000 of 100,011 paths are available.")).toBeVisible();
    await expect(page.getByText(exact ? "100,011 files in 4 folders" : "100,000 listed files in 2 folders")).toBeVisible();
    const photos = folders(page).getByRole("listitem").filter({ hasText: "archive/photos" });
    await expect(photos).toContainText(exact ? "8 files" : "5 listed files");
    if (exact) await expect(folders(page)).toContainText("8 files in 2 other folders");
    await expect(page.getByText("Showing 1–50 of 100,000 listed files.")).toBeVisible();
    await search(page).fill("archive/photos");
    await expect(page.getByText("5 matches.")).toBeVisible();
    await expect(photos).toContainText("5 listed files");
    await search(page).press("Escape");
    await expect(photos).toContainText(exact ? "8 files" : "5 listed files");
    await expect(page.getByRole("button", { name: "Delete all 100,011" })).toBeInViewport();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(640);
  });
}
