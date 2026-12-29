import { Client, dialog, drivesNav, expect, link, row, test, toast } from "./helpers.js";

test.use({ viewport: { width: 640, height: 720 } });

const content = (text) => ({ size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") });

test("resizing keeps the desktop sidebar, selection and preview together", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Print on Monday", "order.txt": "400" });
  await signIn();
  await page.goto(drive.url());
  const plan = row(page, "plan.txt");
  await plan.click();
  const preview = page.locator(".split-detail .file-body");
  await expect(preview).toContainText("Print on Monday");
  for (const width of [1152, 640, 560, 960]) {
    await page.setViewportSize({ width, height: 400 });
    await expect(drivesNav(page)).toBeVisible();
    await expect(plan).toHaveAttribute("aria-selected", "true");
    await expect(preview).toContainText("Print on Monday");
    await expect(page).toHaveURL(drive.url());
    expect(await page.evaluate(() => document.scrollingElement.scrollWidth)).toBe(Math.max(width, 640));
  }
  await plan.press("Enter");
  await expect(page).toHaveURL(drive.url("plan.txt"));
  await page.goBack();
  await expect(plan).toHaveAttribute("aria-selected", "true");
});

test("restoring an earlier version returns to the file in the same window", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "note.txt": "first words\n" });
  await drive.write("note.txt", "second words\n");
  await signIn();
  await page.goto(drive.url("note.txt"));
  await expect(page.getByText("second words")).toBeVisible();
  const history = page.getByRole("complementary", { name: "History" });
  await expect(history).toHaveCount(0);
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  await page.getByRole("menuitem", { name: "History", exact: true }).click();
  await expect(history).toBeInViewport({ ratio: 0.9 });
  await history.getByRole("button", { name: "Close the history" }).click();
  await expect(history).toHaveCount(0);
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  await page.getByRole("menuitem", { name: "History", exact: true }).click();
  await history.getByRole("listitem").nth(1).getByRole("button").click();
  await expect(history).toHaveCount(0);
  await expect(page.getByText("first words")).toBeVisible();
  await page.getByRole("button", { name: "Restore this version" }).click();
  await expect(toast(page, "Restored the version")).toBeVisible();
  expect(await drive.read("note.txt")).toBe("first words\n");
});

test("approve a held deletion and undo the session in Activity", async ({ page, client, signIn }) => {
  const drive = await client.drive(Object.fromEntries(Array.from({ length: 60 }, (_, i) => [`old/${i}.txt`, `${i}`])));
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper with a rather long name", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const agent = (ops) => bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops }, { "Bonito-Session": "s1" });
  const left = async () => (await client.send("GET", `${drive.base}/entries?folder=old&limit=1000`)).entries;
  await agent([{ kind: "put", path: "a-file-the-agent-made-with-a-long-name.txt", content: content("x") }]);
  await expect(agent((await left()).map(({ id, rev }) => ({ kind: "delete", id, base: rev })))).rejects.toThrow(/held/);
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "old")).toBeVisible();
  await page.getByRole("link", { name: /^Needs you/ }).click();
  await page.getByRole("row").filter({ hasText: "Delete 60 files" }).click();
  await expect(page.getByRole("button", { name: "Delete them" })).toBeInViewport({ ratio: 1 });
  await page.getByRole("button", { name: "Delete them" }).click();
  await expect(toast(page, "Deleted.")).toBeVisible();
  expect(await left()).toHaveLength(0);

  await page.goto(drive.url("", "activity"));
  await page.getByRole("grid").getByRole("row").filter({ hasText: "Added a-file-the-agent" }).click();
  await page.getByRole("button", { name: /^Undo what .* did: / }).click();
  await expect(dialog(page)).toContainText("Will be put back");
  await dialog(page).getByRole("button", { name: "Undo", exact: true }).click();
  await expect(toast(page, "Undone")).toBeVisible();
  expect(await left()).toHaveLength(60);
});
