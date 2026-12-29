import { Client, expect, test } from "./helpers.js";

test("long agent names leave the distinguishing folders visible in live and past activity", async ({ page, client, signIn }) => {
  const folders = ["alpha", "beta"];
  const drive = await client.drive({ "alpha/index.md": "First", "beta/index.md": "Second" });
  const actor = (folder) => `Editorial assistant for the annual ${folder === "alpha" ? "report" : "review"}`;
  for (const folder of folders) {
    const { secret } = await client.send("POST", "/v1/tokens", { label: actor(folder), kind: "agent", grants: [{ drive: drive.id, write: true }] });
    const agent = new Client({ url: client.url, token: secret });
    const path = `${folder}/index.md`;
    const { rev } = await drive.stat(path);
    await agent.send("PUT", `${drive.base}/files/${path}?base=${rev}`, "Revised");
  }
  await signIn();
  await page.goto(drive.url("", "activity"));
  const rows = page.getByRole("grid", { name: "Activity" }).getByRole("row");
  for (const width of [1280, 640]) {
    await page.setViewportSize({ width, height: 820 });
    for (const action of ["Working on index.md", "Changed index.md"]) {
      for (const folder of folders) {
        const row = rows.filter({ hasText: action }).filter({ hasText: actor(folder) });
        await expect(row.getByText(folder, { exact: true })).toBeInViewport({ ratio: 1 });
      }
    }
  }
});
