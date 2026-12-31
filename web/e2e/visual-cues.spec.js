import { expect, row, test } from "./helpers.js";

test("file kinds keep distinct colours in a list and turn white in a focused selection", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Notes/a.md": "a", "Budget.csv": "a,b\n", "run.py": "print(1)\n", "Site.pdf": "%PDF-1.4\n", "todo.txt": "Water" });
  await page.emulateMedia({ colorScheme: "light" });
  await signIn();
  await page.goto(drive.url());
  const names = ["Notes", "Budget.csv", "run.py", "Site.pdf", "todo.txt"];
  const colour = (name) => row(page, name).locator("svg.icon[data-kind]").evaluate((icon) => getComputedStyle(icon).stroke);
  await expect(row(page, "Notes")).toBeVisible();
  const light = await Promise.all(names.map(colour));
  expect(new Set(light).size).toBe(names.length);

  await row(page, "Budget.csv").click();
  await expect(row(page, "Budget.csv")).toHaveAttribute("aria-selected", "true");
  await expect.poll(() => colour("Budget.csv")).toBe("rgb(255, 255, 255)");

  await page.emulateMedia({ colorScheme: "dark" });
  await expect.poll(() => colour("Notes")).not.toBe(light[0]);
});

test("Trash says what to do next, with items and without", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Old.txt": "old" });
  await signIn();
  await page.goto(drive.url("", "trash"));
  await expect(page.getByRole("heading", { name: "The trash is empty" })).toBeVisible();
  await expect(page.getByText("Deleted files and folders stay here until you put them back.")).toBeVisible();
  // There is nothing to search yet.
  const search = page.getByRole("searchbox", { name: "Search the trash" });
  await expect(search).toHaveCount(0);

  const { id, rev } = await drive.stat("Old.txt");
  await drive.commit([{ kind: "delete", path: "Old.txt", id, base: rev }]);
  await expect(page.getByRole("row").filter({ hasText: "Old.txt" })).toBeVisible();
  await expect(search).toBeVisible();
  await expect(page.getByRole("heading", { name: "Select an item to preview it" })).toBeVisible();
  await page.getByRole("row").filter({ hasText: "Old.txt" }).click();
  await expect(page.getByRole("button", { name: "Put back", exact: true })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Select an item to preview it" })).toHaveCount(0);
});

test("initials sit beside a member's name without being read out", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.txt": "a" });
  await signIn();
  await page.goto(drive.url("", "people"));
  const me = page.getByRole("list", { name: "People in this drive" }).getByRole("listitem").first();
  const initials = me.locator(".avatar");
  await expect(initials).toHaveAttribute("data-initials", "AR");
  await expect(initials).toHaveAttribute("aria-hidden", "true");
  await expect(me.locator(".who")).toHaveText("Ana Ruiz (you)");
  const [mark, name] = await Promise.all([initials.boundingBox(), me.locator(".who bdi").boundingBox()]);
  expect(name.x).toBeGreaterThan(mark.x + mark.width);
  expect(Math.abs(name.y + name.height / 2 - mark.y - mark.height / 2)).toBeLessThan(2);
});

test("an empty Needs you fills the page", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByRole("heading", { name: "Nothing needs you" })).toBeVisible();
  await expect(page.locator(".split-detail")).toHaveCount(0);
});

test.describe("with files of the same name", () => {
  test.use({ seed: "team" });
  test("a file name in Activity stays whole while its folder gives way", async ({ page, client, signIn }) => {
    const { drives } = await client.send("GET", "/v1/drives");
    await page.setViewportSize({ width: 1280, height: 800 });
    await signIn();
    await page.goto(`${client.url}/activity/${drives.find(({ name }) => name === "Clients").id}`);
    const same = page.getByRole("row").filter({ has: page.locator(".event-where") });
    await expect(same.first()).toBeVisible();
    for (const event of await same.all()) {
      const name = event.locator("b").filter({ hasText: "Account.md" });
      await expect(name).toBeVisible();
      expect(await name.evaluate((el) => el.parentElement.scrollWidth - el.parentElement.clientWidth)).toBeLessThanOrEqual(0);
      expect((await event.locator(".event-where").boundingBox()).width).toBeGreaterThan(40);
    }
  });
});
