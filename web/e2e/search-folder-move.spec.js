import { expect, test } from "./helpers.js";

// The folder has been resolved by ID, but its path changes before the listing reaches the server.
for (const where of ["preview", "open"]) for (const left of ["another folder", "an empty folder", "nothing"]) {
  test(`a folder moves during search ${where}, leaving ${left} in its place`, async ({ page, client, signIn, problems }) => {
    const other = left === "another folder" ? { "B/box/bravo.txt": "bravo" } : left === "an empty folder" ? { "B/box/": "" } : {};
    const drive = await client.drive({ "A/box/alpha.txt": "alpha", ...other });
    if (left === "nothing") problems.allow(new RegExp(`status of 404 .*${drive.base}/entries\\?folder=A%2Fbox`));
    const release = Promise.withResolvers();
    await page.route(`**${drive.base}/changes?*`, async (route) => {
      await release.promise;
      await route.continue().catch(() => {});
    });
    const preview = page.locator(".split-detail");
    const pane = where === "preview" ? preview : page.getByRole("grid", { name: "Files" });
    const read = (url) => url.pathname === `${drive.base}/entries` && url.searchParams.get("folder") === "A/box";
    let armed = where === "preview";
    await page.route(read, async (route) => {
      if (armed) {
        armed = false;
        const moves = left === "nothing" ? [["A", "B"]] : [["A", "hold"], ["B", "A"], ["hold", "B"]];
        for (const [from, to] of moves) {
          const { id, rev } = await drive.stat(from);
          await drive.commit([{ kind: "move", id, base: rev, to }]);
        }
      }
      await route.continue();
    });
    try {
      await page.setViewportSize({ width: 1180, height: 700 });
      await signIn();
      await page.goto(drive.url("", "search") + "?q=box");
      if (where === "open") {
        await expect(preview.getByRole("link", { name: "alpha.txt" })).toBeVisible();
        armed = true;
        await preview.getByRole("button", { name: "Open", exact: true }).click();
      }
      const child = pane.getByRole("link", { name: /alpha\.txt|bravo\.txt/ }).first();
      await expect(child).toBeVisible();
      await expect(child).toHaveText("alpha.txt");
      await expect(child).toHaveAttribute("href", new URL(drive.url("B/box/alpha.txt")).pathname);
      if (where === "open") await expect(page).toHaveURL(drive.url("B/box"));
    } finally {
      release.resolve();
    }
  });
}
