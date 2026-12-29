import { readFile } from "node:fs/promises";
import { expect, link, test } from "./helpers.js";

test.use({ seed: "empty" });

test("Download from an open menu keeps the file on screen when its name is reused", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Plan.txt": "For print", "Template.txt": "Blank form" });
  const plan = await drive.stat("Plan.txt");
  const template = await drive.stat("Template.txt");
  expect(template.rev).toBe(plan.rev);
  await signIn();
  await page.goto(drive.url());
  await link(page, plan.name).click();
  await expect(page.getByText("For print", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  const download = page.getByRole("menuitem", { name: "Download", exact: true });
  await expect(download).toBeVisible();
  await drive.commit([
    { kind: "move", id: plan.id, base: plan.rev, to: "Printed.txt" },
    { kind: "move", id: template.id, base: template.rev, to: plan.name },
  ]);
  const [file] = await Promise.all([page.waitForEvent("download"), download.click()]);
  expect(await readFile(await file.path(), "utf8")).toBe("For print");
  expect(await drive.read(plan.name)).toBe("Blank form");
});
