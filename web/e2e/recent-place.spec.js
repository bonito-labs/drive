import { drivesNav, expect, row, test } from "./helpers.js";

for (const pointer of [false, true]) {
  test.describe(pointer ? "Narrow window with mouse" : "Keyboard", () => {
    if (pointer) test.use({ viewport: { width: 640, height: 568 } });

    const go = (page, name) => drivesNav(page).getByRole("link", { name, exact: true }).click();
    const show = (page) => pointer ? page.getByRole("searchbox").click() : page.keyboard.press("Control+k");
    const recent = (page) => page.getByRole("region", { name: "Recently opened" });
    const maps = (page) => recent(page).getByRole("link").filter({ hasText: "Map.txt" });

    async function visit(page, client, signIn, north, south) {
      const drive = await client.drive({ [north + "/Map.txt"]: "Birds", [south + "/Map.txt"]: "Deer" });
      await signIn();
      await page.goto(drive.url(north + "/Map.txt"));
      await expect(page.getByText("Birds")).toBeVisible();
      await go(page, "Files");
      for (const name of [south, "Map.txt"]) await row(page, name).dblclick();
      await expect(page).toHaveURL(drive.url(south + "/Map.txt"));
      await expect(page.getByText("Deer")).toBeVisible();
      return drive;
    }

    test("the other Map.txt keeps its folder and opens the same file after a move", async ({ page, client, signIn }) => {
      const drive = await visit(page, client, signIn, "North", "South");
      const original = await drive.stat("North/Map.txt");
      await show(page);
      const files = maps(page);
      await expect(files).toHaveCount(1);
      await expect(recent(page).getByRole("heading")).toHaveText(["Recently opened"]);
      const north = files.last();
      await expect(north).toHaveAttribute("href", new URL(drive.url("North/Map.txt")).pathname);
      const expectFolder = async (name) => {
        const folder = north.locator("small");
        await expect(folder).toHaveText(name);
        await expect(folder).toBeVisible();
        await expect(north).toBeInViewport({ ratio: 1 });
        expect(await folder.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
      };
      await expectFolder("North");

      const folder = await drive.stat("North");
      await drive.commit([{ kind: "move", id: folder.id, base: folder.rev, to: "Delta #2" }]);
      await drive.write("North/Map.txt", "Replacement");
      expect((await drive.stat("North/Map.txt")).id).not.toBe(original.id);
      const moved = "Delta #2/Map.txt";
      await expectFolder("Delta #2");
      await expect(north).toHaveAttribute("href", new URL(drive.url(moved)).pathname);
      if (!pointer) {
        await page.keyboard.press("ArrowDown");
        await page.keyboard.press("ArrowDown");
        await expect(north).toBeFocused();
      }
      const [lookup] = await Promise.all([
        page.waitForResponse((res) => res.url() === client.url + drive.base + "/stat?id=" + original.id),
        pointer ? north.click() : page.keyboard.press("Enter"),
      ]);
      expect(await lookup.json()).toMatchObject({ id: original.id, path: moved });
      await expect(page).toHaveURL(drive.url(moved));
      await expect(page.getByText("Birds", { exact: true })).toBeVisible();

      await show(page);
      await expect(files).toHaveCount(1);
      const south = await drive.stat("South/Map.txt");
      await drive.commit([{ kind: "delete", id: south.id, base: south.rev }]);
      await expect(files).toHaveCount(0);
      await expect(recent(page).getByRole("link", { name: "South", exact: true })).toBeVisible();
    });

    test("long folders show the word that tells them apart", async ({ page, client, signIn }) => {
      const survey = "Coastal restoration survey 2026";
      const sides = ["North", "South"];
      const names = sides.map((side) => survey + " " + side);
      const drive = await visit(page, client, signIn, ...names);
      await go(page, "Files");
      await show(page);
      await expect(maps(page)).toHaveCount(2);

      const check = async (folder, side) => {
        const item = maps(page).filter({ hasText: folder });
        await expect(item).toHaveAccessibleName(new RegExp(folder));
        const word = item.getByText(folder, { exact: true });
        expect(await word.evaluate((el, side) => {
          const start = el.textContent.indexOf(side);
          const range = document.createRange();
          range.setStart(el.firstChild, start);
          range.setEnd(el.firstChild, start + side.length);
          const text = range.getBoundingClientRect();
          const clip = el.closest("small").getBoundingClientRect();
          return text.width > 0 && text.left >= clip.left - 1 && text.right <= clip.right + 1;
        }, side), folder).toBe(true);
      };
      for (const [i, side] of sides.entries()) await check(names[i], side);
      const dirs = await Promise.all(names.map((name) => drive.stat(name)));
      await drive.commit(dirs.map(({ id, rev }, i) => ({ kind: "move", id, base: rev, to: sides[i] + " " + survey })));
      for (const side of sides) await check(side + " " + survey, side);
    });
  });
}

test("the whole row opens a file listed beside its folder", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Trips/Day 1.md": "# Day 1\n", "Trips/Day 2.md": "# Day 2\n" });
  await page.setViewportSize({ width: 1280, height: 800 });
  await signIn();
  await page.goto(drive.url());
  await page.getByRole("row").filter({ hasText: "Trips" }).click();
  const item = page.locator(".split-detail li").filter({ hasText: "Day 1.md" });
  await expect(item).toBeVisible();
  // A listing refresh can replace the visible row before it is measured.
  let bounds;
  await expect.poll(async () => {
    bounds = await item.boundingBox();
    return bounds?.width ?? 0;
  }).toBeGreaterThan(12);
  await item.click({ position: { x: bounds.width - 12, y: bounds.height / 2 } });
  await expect(page).toHaveURL(drive.url("Trips/Day 1.md"));
});
