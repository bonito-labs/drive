import { expect, test } from "./helpers.js";

const path = (i) => `old/${String(i).padStart(6, "0")}.txt`;

// Keep the real hold and its folder operation. Only the preview grows to the server's path limit.
async function preview(page, client, files) {
  const drive = await client.drive({ "original.txt": "x" });
  const content = { size: 1, inline: Buffer.from("x").toString("base64") };
  await drive.commit(Array.from({ length: 21 }, (_, i) => ({ kind: "put", path: path(i), content })));
  const { seq } = await client.send("GET", drive.base);
  await expect(client.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), deletes: "hold", ops: [{ kind: "delete", path: "old", base: seq }],
  })).rejects.toThrow(/held/);
  const base = `${drive.base}/holds`;
  const { holds: [hold] } = await client.send("GET", base);
  const detail = await client.send("GET", `${base}/${hold.id}`);
  hold.files = files;
  detail.hold.files = files;
  detail.would.files = files;
  detail.goes = Array.from({ length: 100_000 }, (_, i) => path(i));
  await page.route(client.url + base, (route) => route.fulfill({ json: { holds: [hold] } }));
  await page.route(`${client.url}${base}/${hold.id}`, (route) => route.fulfill({ json: detail }));
  return drive;
}

for (const files of [100_000, 100_010]) {
  const total = files.toLocaleString("en-US");
  test(`a held delete of ${total} files searches the last listed path and renders one page`, async ({ page, client, signIn }) => {
    const drive = await preview(page, client, files);
    await signIn();
    await page.goto(drive.url("", "needs"));
    const search = page.getByRole("searchbox", { name: "Search file paths" });
    const list = page.getByRole("list", { name: "What would be deleted" });
    const rows = list.getByRole("listitem", { includeHidden: true });
    const capped = files > 100_000;
    const count = capped ? "100,000 listed files" : "100,000 files";
    await expect(page.getByRole("heading", { name: `Delete ${total} files` })).toBeVisible();
    await expect(page.getByText(`Showing 1–50 of ${count}.`)).toBeVisible();
    await expect(rows).toHaveCount(50);
    await expect(page.getByRole("list", { name: "Folders" })).toContainText(count);
    if (capped) await expect(page.getByText("Only 100,000 of 100,010 paths are available.")).toBeVisible();
    else await expect(page.getByText(/Only 100,000 of/)).toHaveCount(0);
    await search.fill("OLD/099999.TXT");
    await expect(rows).toHaveCount(1);
    await expect(list.getByTitle("old/099999.txt", { exact: true })).toBeVisible();
    await expect(page.getByText(`Your choice applies to all ${total} files.`)).toBeVisible();
    await expect(page.getByRole("button", { name: `Delete all ${total}`, exact: true })).toBeEnabled();
    if (capped) {
      await search.fill("old/100000.txt");
      await expect(page.getByText("No matches in the listed paths.")).toBeVisible();
    }
    await search.clear();
    await expect(rows).toHaveCount(50);
  });
}
