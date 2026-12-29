import { expect, test } from "./helpers.js";

test("a file comes before its second version in a search", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Launch plan (conflict Codex 2026-12-25).md": "theirs", "Launch plan.md": "ours", "Old launch plan.md": "old" });
  await signIn();
  await page.goto(drive.url("", "search"));
  await page.getByRole("searchbox").fill("launch plan");
  const names = page.getByRole("grid", { name: "Results" }).locator("a.name");
  await expect(names).toHaveText(["Launch plan.md", "Launch plan (conflict Codex 2026-12-25).md", "Old launch plan.md"]);
});
