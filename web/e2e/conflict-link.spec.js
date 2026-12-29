import { expect, link, test } from "./helpers.js";

test.use({ seed: "empty" });

for (const [width, name, renamed] of [
  [1031, "plan.txt", "final plan.txt"],
  [641, `${"north pier survey ".repeat(6)}plan.txt`, `${"south steps survey ".repeat(6)}plan.txt`],
]) {
  test(`a conflict copy leads to its renamed original at ${width}px, and can wait`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ [name]: "Meet on Monday.\n" });
    const { rev } = await drive.stat(name);
    const { entry } = await drive.write(name, "Meet on Tuesday.\n");
    const { outcome, copy } = await client.send("PUT", `${drive.base}/files/${encodeURIComponent(name)}?base=${rev}&on_conflict=copy`, "Meet on Wednesday.\n");
    expect(outcome).toBe("copied");
    await drive.commit([{ kind: "move", id: entry.id, base: entry.rev, to: renamed }]);
    const { seq } = await client.send("GET", drive.base);

    await page.setViewportSize({ width, height: 680 });
    await signIn();
    await page.goto(drive.url(copy.path));
    const bar = page.locator(".reading-bar");
    const compare = bar.locator(".version-link");
    await expect(compare).toBeInViewport({ ratio: 1 });
    expect(await compare.textContent()).toBe("Compare");
    await expect(compare).toHaveAccessibleName("Compare with original");
    await expect(compare).toHaveAttribute("title", "Compare with original");
    await expect(compare).toHaveAccessibleDescription("This is a conflict copy.");
    expect(await bar.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    await compare.press("Enter");

    await expect(page).toHaveURL(drive.url(`conflict/${copy.id}`, "needs"));
    const detail = page.locator(".needs-detail");
    await expect(detail.locator(".bar-title")).toHaveAttribute("title", renamed);
    await expect(detail.locator(".line.del .src")).toHaveText("Meet on Tuesday.");
    await expect(detail.locator(".line.add .src")).toHaveText("Meet on Wednesday.");
    await expect(detail.getByRole("group", { name: "Which to keep" }).getByRole("button")).toHaveCount(3);

    await page.goto(drive.url());
    await expect(link(page, renamed)).toBeVisible();
    expect((await client.send("GET", drive.base)).seq).toBe(seq);
    expect((await drive.paths()).sort()).toEqual([renamed, copy.path].sort());
  });
}
