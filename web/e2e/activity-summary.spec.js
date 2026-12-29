import { dialog, expect, test } from "./helpers.js";

test("path and person filters fit beside Activity and survive a trip into a change", async ({ page, server, client, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  const label = "Claude Code on studio (for you)";
  await signIn();
  await page.goto(`${server.url}/activity/${id}`);
  const field = page.getByRole("searchbox", { name: "Filter by path" });
  const who = page.getByRole("combobox", { name: "Show changes by" });
  const title = page.getByRole("heading", { name: "Activity", exact: true });
  await expect(who.getByRole("option", { name: label })).toHaveCount(1);
  for (const width of [1031, 1280]) {
    await page.setViewportSize({ width, height: 658 });
    await expect(title).toBeVisible();
    for (const control of [field, who]) {
      await expect(control).toBeInViewport({ ratio: 1 });
      const box = await control.boundingBox();
      const heading = await title.boundingBox();
      expect(box.y).toBeLessThan(heading.y + heading.height);
      expect(box.y + box.height).toBeGreaterThan(heading.y);
    }
  }
  await who.selectOption({ label });
  await field.fill("1 overview.md");
  const change = page.getByRole("row").filter({ hasText: "1 overview.md" });
  await change.click();
  await expect(page.getByRole("heading", { name: "Claude Code on studio" })).toBeVisible();
  await expect(page.getByRole("link", { name: "1 overview.md" })).toBeVisible();
  await page.getByRole("link", { name: "1 overview.md" }).click();
  await expect(page.locator(".file-body")).toBeVisible();
  await page.goBack();
  await expect(field).toHaveValue("1 overview.md");
  await expect(who.locator("option:checked")).toHaveText(label);
  await expect(change).toBeVisible();
});

test("a shared folder and action stay above the files, including when filtered", async ({ page, client, signIn }) => {
  const files = Array.from({ length: 16 }, (_, i) => [`Team/Report/part-${i}.md`, "Draft"]);
  const drive = await client.drive(Object.fromEntries(files));
  await page.setViewportSize({ width: 1031, height: 400 });
  await signIn();
  await page.goto(drive.url("", "activity"));
  await page.getByRole("searchbox", { name: "Filter by path" }).fill("part-5.md");
  const detail = page.locator(".split-detail");
  const heading = detail.locator("header");
  await expect(heading).toContainText("Added 16 files to Team/Report");
  await expect(detail.getByRole("region", { name: /^Added Team\/Report\// })).toHaveCount(16);
  await expect(detail.getByRole("link").first()).toHaveText("part-5.md");
  await expect(detail.locator(".change-head").filter({ hasText: /Added|Report/ })).toHaveCount(0);
  await detail.getByRole("link").last().scrollIntoViewIfNeeded();
  await expect(heading).toBeInViewport({ ratio: 1 });
  await heading.getByRole("button", { name: /^Undo/ }).click();
  // The two folders were created by the same commit as the files.
  await expect(dialog(page).getByRole("listitem")).toHaveText(["Team", "Team/Report", ...files.map(([path]) => path).sort()]);
  await dialog(page).getByRole("button", { name: "Cancel" }).click();
});

test("separate folders and previous names stay with each file", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "East/plan.md": "East", "East/budget.md": "Cost", "West/plan.md": "West" });
  await signIn();
  await page.goto(drive.url("", "activity"));
  const detail = page.locator(".split-detail");
  for (const folder of ["East", "West"]) {
    const file = detail.getByRole("region", { name: `Added ${folder}/plan.md` });
    await expect(file.locator(".change-head")).toContainText(folder);
    await expect(file.locator(".change-head")).toContainText("Added");
  }
  const ops = [];
  for (const name of ["plan", "budget"]) {
    const { id, rev } = await drive.stat(`East/${name}.md`);
    ops.push({ kind: "move", id, base: rev, to: `East/${name}-final.md` });
  }
  await client.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops }, { "Bonito-Session": "rename" });
  await page.getByRole("row").filter({ hasText: "Renamed 2 files" }).click();
  await expect(detail.getByText("was plan.md")).toBeVisible();
  await expect(detail.getByText("was budget.md")).toBeVisible();
  await expect(detail.getByText("Renamed", { exact: true })).toHaveCount(2);
});
