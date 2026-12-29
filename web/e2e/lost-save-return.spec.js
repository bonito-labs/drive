import { expect, test } from "./helpers.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });

for (const via of ["Go back", "Continue"]) {
  for (const undo of [false, true]) {
    test(`${via} keeps ${undo ? "an Undo" : "further typing"} when a save arrived before the change feed`, async ({ page, client, signIn, problems }) => {
      problems.allow(/status of 500 .*\/commits$/);
      const original = "first\n";
      const next = undo ? original : "sent, with more\n";
      const drive = await client.drive({ "plan.txt": original });
      const feed = Promise.withResolvers();
      await page.route(`**${drive.base}/changes?*`, async (route) => {
        await feed.promise;
        await route.continue().catch(() => {});
      });
      await signIn();
      await page.goto(drive.url("plan.txt"));
      await button(page, "Edit").click();
      const box = page.getByRole("textbox", { name: "Text of plan.txt" });
      const save = button(page, "Save");
      await box.fill("sent\n");
      await page.route(`**${drive.base}/commits`, async (route) => {
        expect((await route.fetch()).ok()).toBe(true);
        await route.fulfill({ status: 500 });
      }, { times: 1 });
      try {
        await save.click();
        await expect(page.getByRole("alert")).toContainText("Not saved");
        expect(await drive.read("plan.txt")).toBe("sent\n");
        const arrived = await drive.stat("plan.txt");
        await box.fill(next);
        if (via === "Go back") await page.locator(".crumb").first().click();
        else await button(page, "Keep draft").click();
        await expect(box).toHaveCount(0);
        await button(page, via).click();
        await expect(box).toHaveValue(next);
        await expect(save).toBeEnabled();
        const request = page.waitForRequest(`**${drive.base}/commits`);
        await save.click();
        expect((await request).postDataJSON().ops[0].base).toBe(arrived.rev);
        await expect(page.locator(".save-state")).toHaveText("Saved");
        expect(await drive.read("plan.txt")).toBe(next);
      } finally {
        feed.resolve();
      }
    });
  }
}
