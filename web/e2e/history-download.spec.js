import { readFile } from "node:fs/promises";
import { expect, link, test } from "./helpers.js";

for (const width of [1280, 640]) {
  test(`More downloads the version being read, even after a rename at ${width}px`, async ({ page, client, signIn }) => {
    await page.setViewportSize({ width, height: 760 });
    const first = "Delivery on Tuesday.\n";
    const latest = "Delivery on Friday.\n";
    const drive = await client.drive({ "Draft.txt": first });
    const { id, rev } = await drive.stat("Draft.txt");
    const name = "Delivery plan.txt";
    await drive.commit([{ kind: "move", id, base: rev, to: name }]);
    await drive.write(name, latest);
    await signIn();
    await page.goto(drive.url());
    const more = page.getByRole("button", { name: "More actions", exact: true });
    const menu = page.getByRole("menu", { name: "File actions" });
    await link(page, name).click();
    await more.click();
    await menu.getByRole("menuitem", { name: "History" }).click();
    const history = page.getByRole("complementary", { name: "History" });
    await history.getByRole("listitem").last().getByRole("button").click();
    await expect(page.getByText(first.trim(), { exact: true })).toBeVisible();
    await more.click();
    const [file] = await Promise.all([
      page.waitForEvent("download"), menu.getByRole("menuitem", { name: /^Download/ }).click(),
    ]);
    expect(await readFile(await file.path(), "utf8")).toBe(first);
    expect(new URL(file.url()).searchParams.get("rev")).toBe(String(rev));
    expect(file.suggestedFilename()).toBe(name);

    await more.click();
    await expect(menu.getByRole("menuitem", { name: "Download this version", exact: true })).toBeVisible();
    await expect(menu.getByRole("menuitem", { name: "Share this version…", exact: true })).toBeVisible();
    await expect(menu.getByRole("menuitem", { name: /Open|^Share…$|Rename|Move/ })).toHaveCount(0);
    await page.keyboard.press("Escape");
    await page.getByRole("button", { name: "Back to now" }).click();
    await expect(page.getByText(latest.trim(), { exact: true })).toBeVisible();
    await more.click();
    await expect(menu.getByRole("menuitem", { name: "Rename" })).toBeVisible();
    const [current] = await Promise.all([
      page.waitForEvent("download"), menu.getByRole("menuitem", { name: "Download", exact: true }).click(),
    ]);
    expect(await readFile(await current.path(), "utf8")).toBe(latest);
    expect(await drive.read(name)).toBe(latest);
  });
}
