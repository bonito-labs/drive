import { Client, dialog, expect, test, toast } from "./helpers.js";

test("a real session undo restores six prices and keeps the later date", async ({ client, page, signIn }) => {
  const files = ["Launch plan.md", "Pricing.md", "FAQ.md", "Press kit.md", "Newsletter.md", "Sales brief.md"];
  const text = (path, price, date) => `Price: $${price}\n` + (path === files[0] ? `\nLaunch: ${date}\n` : "");
  const drive = await client.drive(Object.fromEntries(files.map((path) => [path, text(path, 29, "May 7")])));
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Claude", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const agent = new Client({ url: client.url, token: secret });
  for (const path of files) {
    const data = Buffer.from(text(path, 49, "May 7"));
    const op = { kind: "put", path, base: (await drive.stat(path)).rev, content: { size: data.length, inline: data.toString("base64") } };
    await agent.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops: [op] }, { "Bonito-Session": "pricing" });
  }
  await drive.write(files[0], text(files[0], 49, "May 14"));
  await signIn();
  await page.goto(drive.url("", "activity"));
  await page.getByRole("grid", { name: "Activity" }).getByRole("row").filter({ hasText: "Claude" }).filter({ hasText: "5 other files" }).click();
  await page.getByRole("button", { name: /^Undo what .* did: / }).click();
  await expect(dialog(page).getByRole("list", { name: "Will be put back" }).getByRole("listitem")).toHaveCount(6);
  await dialog(page).getByRole("button", { name: "Undo", exact: true }).click();
  await expect(toast(page, "Undone")).toBeVisible();
  for (const path of files) expect(await drive.read(path)).toBe(text(path, 29, "May 14"));
});
