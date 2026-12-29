import { readFile } from "node:fs/promises";
import { expect, link, showFileMode, test, toggleHistory } from "./helpers.js";

test("JSON preview keeps exact numbers, key order, escapes and duplicate keys", async ({ page, client, signIn }) => {
  const name = "data #50% 雪.JSON";
  const source = String.raw`{"id":9007199254740993,"2":1.20e-7,"id":"a\"},[b","meta":{"tags":[]}}`;
  const drive = await client.drive({ [name]: source });
  await signIn();
  await page.setViewportSize({ width: 640, height: 760 });
  await page.goto(drive.url(name));
  const code = page.getByRole("region", { name: "Formatted JSON" });
  await expect(code).toBeVisible();
  expect(await code.textContent()).toBe(String.raw`{
  "id": 9007199254740993,
  "2": 1.20e-7,
  "id": "a\"},[b",
  "meta": {
    "tags": []
  }
}
`);
  await page.getByRole("button", { name: "More actions", exact: true }).press("Enter");
  await page.getByRole("menuitemradio", { name: "Source", exact: true, checked: false }).press("Enter");
  await expect(page.locator(".code .line")).toHaveCount(1);
  expect(await page.locator(".code").textContent()).toBe(source + "\n");
  expect(await drive.read(name)).toBe(source);
});

test("JSON Lines aligns fields by name in Quick Look and opens the original source", async ({ page, client, signIn }) => {
  const name = "runs.ndjson";
  const source = '{"id":9007199254740993,"run":{"args":["a,b",2]}}\r\n{"status":"<b>done</b>","id":2}\n';
  const drive = await client.drive({ [name]: source });
  await signIn();
  await page.goto(drive.url());
  await link(page, name).click();
  await page.keyboard.press("Space");
  const dialog = page.getByRole("dialog");
  const table = dialog.getByRole("table", { name: "JSON Lines" });
  await expect(table.getByRole("columnheader")).toHaveText(["id", "run", "status"]);
  await expect(table.getByRole("cell")).toHaveText(["9007199254740993", '{"args":["a,b",2]}', "", "2", "", '"<b>done</b>"']);
  await expect(table.locator("b")).toHaveCount(0);
  await page.keyboard.press("Enter");
  await showFileMode(page, "Source");
  await expect(page.locator(".code .line")).toHaveCount(2);
  await expect(page.locator(".code")).toContainText(source);
});

test("invalid or ambiguous records stay in source order", async ({ page, client, signIn }) => {
  const files = {
    "partial.json": '{"id":2,',
    "duplicates.jsonl": '{"id":1,"id":2}',
    "broken.jsonl": '{"result":3}\nunfinished',
    "nested.json": "[".repeat(400) + "0" + "]".repeat(400),
  };
  const drive = await client.drive(files);
  await signIn();
  for (const [name, source] of Object.entries(files)) {
    await page.goto(drive.url(name));
    await expect(page.locator(".code")).toHaveText(source);
  }
});

test("dense logs keep the whole range searchable without a node for each line", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const source = "ok\n".repeat(5000) + "first failure" + "abc".repeat(150) + "\n" + "ok\n".repeat(180000);
  await drive.write("trace.log", source);
  await signIn();
  await page.goto(drive.url("trace.log"));
  const code = page.locator(".code");
  await expect(code).toBeVisible();
  expect(await code.locator(".line").count()).toBeLessThan(1000);
  expect(await code.textContent()).toBe(source.slice(0, 512 * 1024));
  const match = code.locator(".line").filter({ hasText: "first failure" });
  await expect(match.locator(".no")).toHaveAttribute("data-no", /^5001\n5002\n/);
  await match.scrollIntoViewIfNeeded();
  await expect(match).toBeInViewport();
  await expect.poll(() => match.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await expect(page.getByRole("link", { name: "Download" })).toHaveAttribute("href", /rev=\d+&download=1/);
});

test("unreadable media offer a download", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "broken.png": "bad photo", "broken.wav": "bad sound", "broken.mp4": "bad movie" });
  await signIn();
  for (const name of ["broken.png", "broken.wav", "broken.mp4"]) {
    await page.goto(drive.url(name));
    await expect(page.getByRole("link", { name: /Download/ })).toBeVisible();
  }
});

test("an older binary preview downloads the selected revision", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "record.bin": "old\0bytes" });
  await drive.write("record.bin", "new\0bytes");
  await signIn();
  await page.goto(drive.url("record.bin"));
  await toggleHistory(page);
  await page.getByRole("complementary", { name: "History" }).getByRole("listitem").nth(1).getByRole("button").click();
  await expect(page.getByText(/^Version from /)).toBeVisible();
  const download = page.waitForEvent("download");
  await page.getByRole("link", { name: /Download/ }).click();
  expect(await readFile(await (await download).path(), "utf8")).toBe("old\0bytes");
});
