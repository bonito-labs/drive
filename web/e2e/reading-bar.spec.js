import { test, expect } from "./helpers.js";

test("the document leads and task markers remain read-only at every width", async ({ page, server, client, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  await signIn();
  for (const [width, path] of [[1031, ""], [640, ""], [1031, "/README.md"], [640, "/README.md"]]) {
    await page.setViewportSize({ width, height: 658 });
    await page.goto(`${server.url}/files/${id}${path}`);
    const bar = page.locator(".reading-bar");
    const compare = bar.getByRole("link", { name: "Compare 2 versions" });
    await expect(compare).toBeVisible();
    const doc = page.getByRole("article");
    await expect(doc.getByRole("heading", { name: "Field notes" })).toBeVisible();
    await expect(doc.getByRole("checkbox", { checked: true, disabled: true })).toHaveAccessibleName("Done");
    await expect(doc.getByRole("checkbox", { checked: false, disabled: true })).toHaveAccessibleName("To do");
    const fit = await bar.evaluate((el) => {
      const { height, right } = el.getBoundingClientRect();
      const link = el.querySelector(".version-link").getBoundingClientRect();
      const name = el.querySelector(".bar-title, .crumbs").getBoundingClientRect();
      const title = el.querySelector(".bar-title, .crumb[aria-current]");
      return height <= 56 && title.scrollWidth <= title.clientWidth && name.right <= link.left && link.right < right && el.scrollWidth <= el.clientWidth;
    });
    expect(fit).toBe(true);
    expect(await doc.locator(".task input").evaluateAll((boxes) => boxes.every((box) =>
      getComputedStyle(box).backgroundColor === "rgba(0, 0, 0, 0)"))).toBe(true);
  }
});

test("the file menu includes details, and Source returns directly to the document", async ({ page, client, signIn }) => {
  const text = "# Plans\n\n- [x] Done\n- [ ] Review\n";
  const drive = await client.drive({ "plans.md": text });
  await signIn();
  await page.goto(drive.url("plans.md"));
  const more = page.getByRole("button", { name: "More actions" });
  await more.press("Enter");
  const menu = page.getByRole("menu", { name: "File actions" });
  await expect(menu).toContainText("plans.md");
  await expect(menu).toContainText(`${text.length} bytes`);
  await menu.getByRole("menuitemradio", { name: "Source" }).press("Enter");
  await expect(page.getByRole("region", { name: "Source" })).toContainText("- [ ] Review");
  await page.getByRole("button", { name: /Back to preview/ }).press("Enter");
  await expect(page.getByRole("article")).toBeVisible();
  expect(await drive.read("plans.md")).toBe(text);
});

test("what changed in a file is one click away, and the open file says who changed it", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plans.md": "One\n", "photo.zip": "PK" });
  await drive.write("plans.md", "One\nTwo\n");
  await signIn();
  await page.goto(drive.url());
  await page.getByRole("row", { name: /^photo.zip/ }).click();
  await expect(page.locator(".split-detail").getByRole("heading", { name: "photo.zip" })).toBeVisible();
  await expect(page.getByRole("button", { name: "What changed" })).toHaveCount(0);
  await page.getByRole("row", { name: /^plans.md/ }).click();
  await page.getByRole("button", { name: "What changed" }).click();
  await expect(page.locator(".line.add")).toContainText("Two");
  await page.goto(drive.url("plans.md"));
  await page.getByRole("button", { name: "You changed it just now" }).click();
  await expect(page.locator(".line.add")).toContainText("Two");
  await page.getByRole("button", { name: /Back to preview/ }).click();
  await expect(page.getByRole("article")).toBeVisible();
});
