import { expect, test } from "./helpers.js";

test("the matching text and the folder distinguishing each file fit in a narrow result", async ({ client, page, signIn }) => {
  const drive = await client.drive({
    "Reports/Harbor/2026/Salinity.md": "The marsh survey recorded salinity at high tide.",
    "Reports/Inlet/2026/Salinity.md": "The conservation group recorded salinity at low tide.",
    "Records.txt": "水鳥観察調査記録環境調査水鳥観察調査記録環境調査 salinity rose.",
  });
  await signIn();
  await page.goto(drive.url("", "search") + "?q=salinity");
  const grid = page.getByRole("grid", { name: "Results" });
  const matches = grid.locator(".under mark");
  await expect(matches).toHaveCount(3);
  for (const width of [640, 800, 1031, 1440]) {
    await page.setViewportSize({ width, height: 720 });
    for (const [text, folder] of [["high tide", "Harbor"], ["low tide", "Inlet"]]) {
      const row = grid.getByRole("row").filter({ hasText: text });
      await expect(row.getByText(folder, { exact: true }).filter({ visible: true })).toHaveCount(1);
    }
    for (const mark of await matches.all()) await expect(mark).toBeInViewport({ ratio: 1 });
  }
  await page.setViewportSize({ width: 640, height: 640 });
  await grid.getByRole("row").filter({ hasText: "low tide" }).dblclick();
  await expect(page).toHaveURL(drive.url("Reports/Inlet/2026/Salinity.md"));
});
