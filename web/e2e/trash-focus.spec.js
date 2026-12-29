import { dialog, drivesNav, expect, link, test, toast } from "./helpers.js";

test("Trash shows the folder and author once in a narrow window and still restores the preview", async ({ page, client, signIn }) => {
  const name = "Plans for December.md";
  const path = `Planning notes/${name}`;
  const drive = await client.drive({ [path]: "Next steps" });
  const { id, rev } = await drive.stat(path);
  await drive.commit([{ kind: "delete", id, path, base: rev }]);
  await signIn();
  await page.goto(drive.url("", "trash"));
  const row = page.getByRole("row").filter({ hasText: name });
  await page.setViewportSize({ width: 1440, height: 800 });
  await expect(page.getByRole("columnheader", { name: "Deleted by" })).toBeVisible();
  for (const width of [820, 720, 640]) {
    await page.setViewportSize({ width, height: 720 });
    await expect(drivesNav(page)).toBeVisible();
    await expect(row.getByText("Planning notes", { exact: true })).toHaveCount(1);
    await expect(row.getByText("You", { exact: true })).toHaveCount(1);
    await expect.poll(() => row.locator(".name").evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  }
  await row.click();
  await expect(page.getByText("Next steps")).toBeVisible();
  await page.getByRole("button", { name: "Put back" }).click();
  await toast(page, "Put back").getByRole("button", { name: "Undo" }).click();
  await expect(row).toBeVisible();
});

test("a long upload queue leaves room to navigate, stop, continue and retry", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "readme.md": "Read me", "notes/": "" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "readme.md")).toBeVisible();
  const panel = page.getByRole("region", { name: "Uploads" });
  const add = (name, text) => page.locator("input[type=file][multiple]").setInputFiles({
    name, mimeType: "text/plain", buffer: Buffer.from(text),
  });
  const { promise, resolve } = Promise.withResolvers();
  await page.route("**/blocks/missing", async (route) => {
    await promise;
    await route.continue().catch(() => {});
  });
  try {
    await add("first.txt", "x".repeat(100_000));
    for (let i = 1; i <= 9; i++) await add(`file-${i}.txt`, `File ${i}`);
    await expect(panel).toContainText("file-9.txt");
    await expect(drivesNav(page).getByRole("link", { name: "Trash" })).toBeInViewport();
    await page.setViewportSize({ width: 640, height: 480 });
    await expect(link(page, "readme.md")).toBeInViewport();
    await expect(panel.getByRole("button", { name: "Stop" })).toHaveCount(1);
    await panel.getByText("9 waiting").click();
    await expect(link(page, "readme.md")).toBeInViewport();
    await panel.getByRole("group", { name: "file-9.txt" }).getByRole("button", { name: "Stop" }).click();
    await panel.getByText("8 waiting").click();
    await panel.getByRole("button", { name: "Continue" }).click();
    await expect(panel.getByText("9 waiting")).toBeVisible();
  } finally {
    resolve();
  }
  await expect(link(page, "file-9.txt")).toBeVisible();
  await add("notes", "local notes");
  await dialog(page).getByRole("button", { name: "Replace" }).click();
  await expect(panel.getByText("notes: A folder with this name is already there.")).toBeVisible();
  await panel.getByRole("button", { name: "Try again" }).click();
  await dialog(page).getByRole("button", { name: "Keep both" }).click();
  await expect(link(page, "notes 2")).toBeVisible();
  expect(await drive.read("notes 2")).toBe("local notes");
});

test("a narrow window can show every upload error without losing the folder", async ({ page, client, signIn }) => {
  const names = Array.from({ length: 7 }, (_, i) => `chapter-${i + 1}`);
  const drive = await client.drive(Object.fromEntries(names.map((name) => [`${name}/`, ""])));
  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, names[0])).toBeVisible();
  await page.locator("input[type=file][multiple]").setInputFiles(names.map((name) => ({
    name, mimeType: "text/plain", buffer: Buffer.from("Draft"),
  })));
  await dialog(page).getByRole("button", { name: "Replace" }).click();
  const panel = page.getByRole("region", { name: "Uploads" });
  await expect(panel).toContainText("7 files did not arrive");
  await expect(panel.getByRole("listitem")).toHaveCount(5);
  await panel.getByRole("button", { name: "Show more errors" }).click();
  await expect(panel.getByRole("listitem")).toHaveCount(7);
  await expect(link(page, names[0])).toBeInViewport();
  await expect(panel.getByRole("button", { name: "Try again" })).toBeVisible();
});
