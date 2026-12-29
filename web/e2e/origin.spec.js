import { dialog, expect, test, toggleHistory } from "./helpers.js";

// Pictures for a person to look at, when a folder for them is named.
const shot = (page, name) => process.env.SHOTS && page.screenshot({ path: `${process.env.SHOTS}/${name}.png` });

/** Writes `path` as made from the current versions of `from`. */
async function make(drive, path, text, from) {
  const reads = await Promise.all(from.map(async (one) => {
    const { id, rev } = await drive.stat(one);
    return { id, rev };
  }));
  const bytes = Buffer.from(text);
  const { rev } = await drive.stat(path).catch(() => ({ rev: 0 }));
  await drive.client.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), reads, ops: [{ kind: "put", path, base: rev, content: { size: bytes.length, inline: bytes.toString("base64") } }],
  });
}

const history = (page) => page.getByRole("complementary", { name: "History" });
const notice = (page) => page.locator(".file-body .notice.warn");

test("says what a file was made from, and when that changed", async ({ page, client, signIn, problems }, info) => {
  // WebKit reports the style it injects itself to take a screenshot.
  problems.allow(/web-inspector:|Refused to apply a stylesheet/);
  const drive = await client.drive({ "numbers.csv": "station,count\nA,1\n", "b.txt": "b", "c.txt": "c", "photo.bin": "\u0000\u0001" });
  await make(drive, "report.md", "# Report\n", ["numbers.csv", "b.txt", "photo.bin"]);
  await signIn();
  let asked = 0;
  page.on("request", (request) => request.url().includes("/inputs?") && asked++);
  await page.goto(drive.url("report.md"));
  await toggleHistory(page);
  const made = history(page).getByRole("button", { name: "Made from b.txt and 2 others" });
  await expect(made).toBeVisible();
  await expect(notice(page)).toHaveCount(0);
  await shot(page, `w2-origin-made${info.project.name === "chromium" ? "" : "-webkit"}`);
  const before = asked;
  await drive.write("c.txt", "not an input");
  await page.waitForTimeout(500);
  expect(asked).toBe(before);
  await made.press("Enter");
  await expect(dialog(page).getByRole("link", { name: "numbers.csv" })).toBeVisible();
  await expect(dialog(page).getByText("Not changed")).toHaveCount(3);
  await page.keyboard.press("Escape");

  await drive.write("numbers.csv", "station,count\nA,2\n");
  await expect(notice(page)).toContainText("numbers.csv, which this was made from, has changed since.");
  await expect(made).toHaveCount(0);
  await drive.write("photo.bin", "\u0000\u0001\u0002");
  await expect(notice(page)).toContainText("2 files this was made from have changed since.");
  await notice(page).getByRole("button", { name: "See what changed" }).press("Enter");
  await expect(dialog(page).locator(".line.del .src")).toHaveText("A,1\n");
  await expect(dialog(page).locator(".line.add .src")).toHaveText("A,2\n");
  await expect(dialog(page)).toContainText("Not a text file. The size went from 2 bytes to 3 bytes.");
  await expect(dialog(page)).toContainText("1 other file did not change.");
  await expect(dialog(page).locator(".input-who").first()).toContainText("You");
  const snap = (name) => shot(page, `w2-origin-${name}${info.project.name === "chromium" ? "" : "-webkit"}`);
  await snap("light");
  await page.emulateMedia({ colorScheme: "dark" });
  await snap("dark");
  await page.emulateMedia({ colorScheme: "light" });
  await page.setViewportSize({ width: 640, height: 844 });
  await snap("640");
  expect(await dialog(page).evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
  await page.keyboard.press("Escape");
  await history(page).getByRole("button", { name: "Close the history" }).click();
  await snap("640-notice");
  expect(await page.locator("main").evaluate((main) => main.scrollWidth - main.clientWidth)).toBe(0);
  await page.setViewportSize({ width: 1280, height: 720 });
  await snap("notice");

  const entry = await drive.stat("b.txt");
  await drive.commit([{ kind: "delete", id: entry.id, base: entry.rev }]);
  await expect(notice(page)).toContainText("3 files");
  await notice(page).getByRole("button", { name: "See what changed" }).click();
  await expect(dialog(page).getByText("deleted", { exact: true })).toBeVisible();
  await dialog(page).getByRole("link", { name: "numbers.csv" }).click();
  await expect(dialog(page)).toHaveCount(0);
  await expect(page).toHaveURL(drive.url("numbers.csv"));
});

test("an earlier version has its own inputs, and a file without any says nothing", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.txt": "a", "plain.txt": "p" });
  await make(drive, "out.txt", "one", ["a.txt"]);
  const { rev } = await drive.stat("out.txt");
  await drive.write("out.txt", "two, by hand");
  await drive.write("a.txt", "a again");
  await signIn();
  await page.goto(`${drive.url("out.txt")}?v=${rev}`);
  await expect(notice(page)).toContainText("a.txt, which this was made from, has changed since.");
  const answered = page.waitForResponse(/\/inputs\?/);
  await page.goto(drive.url("out.txt"));
  await answered;
  await expect(page.locator(".code")).toHaveText("two, by hand\n");
  await toggleHistory(page);
  await expect(history(page).getByRole("listitem")).toHaveCount(2);
  await expect(notice(page)).toHaveCount(0);
  await expect(page.locator(".made-from")).toHaveCount(0);
});
