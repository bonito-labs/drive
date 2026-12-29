import { Client, expect, test } from "./helpers.js";

test("Activity can show the work of all agents and leave out what people did", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "mine.md": "a" });
  const filter = page.getByRole("combobox", { name: "Show changes by" });
  await signIn();
  await page.goto(drive.url("", "activity"));
  const rows = page.getByRole("grid", { name: "Activity" }).getByRole("row");
  await expect(rows.filter({ hasText: "mine.md" })).toBeVisible();
  await expect(filter.getByRole("option")).toHaveText(["Everyone", "You"]);
  for (const label of ["Writer", "Editor"]) {
    const { secret } = await client.send("POST", "/v1/tokens", { label, kind: "agent", grants: [{ drive: drive.id, write: true }] });
    const agent = new Client({ url: client.url, token: secret });
    await agent.send("PUT", `${drive.base}/files/${label}.md?base=0`, "text");
  }
  await filter.selectOption({ label: "All agents" });
  await expect(rows.filter({ hasText: "Writer.md" })).toBeVisible();
  await expect(rows.filter({ hasText: "Editor.md" })).toBeVisible();
  await expect(rows.filter({ hasText: "mine.md" })).toHaveCount(0);
  await filter.selectOption({ label: "Everyone" });
  await expect(rows.filter({ hasText: "mine.md" })).toBeVisible();
});
