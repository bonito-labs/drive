import { Client, dialog, expect, test, toast } from "./helpers.js";

test("the demo ignores fragments other than a drive ID", async ({ page, server }) => {
  await page.goto(server.url + "/demo/#drv_test/../other");
  await expect(page.getByRole("link", { name: "Set up Bonito Drive" })).toHaveAttribute("href", "https://github.com/bonito-labs/drive#quickstart");
});

test("the public demo previews, cancels and replays a session undo", async ({ page, server }) => {
  await page.goto(server.url + "/demo/");
  await expect(page.getByRole("link", { name: "Set up Bonito Drive" })).toBeVisible();
  const prices = page.locator("tbody tr:not(.date) td:last-child");
  const date = page.locator("tbody tr.date td");
  const click = (name) => page.getByRole("button", { name, exact: true }).click();
  await expect(prices).toHaveText(Array(6).fill("$49"));
  await click("Preview undo");
  await expect(date).toHaveText(["May 14", "May 14"]);
  await click("Cancel");
  await expect(prices).toHaveText(Array(6).fill("$49"));
  await click("Preview undo");
  await click("Undo session");
  await expect(prices).toHaveText(Array(6).fill("$29"));
  await expect(date).toHaveText(["May 14", "May 14"]);
  await click("Try again");
  await expect(prices).toHaveText(Array(6).fill("$49"));
  await expect(date).toHaveText(["May 7", "May 14"]);
});

test("a real session undo restores the six demo prices and keeps the later date", async ({ client, page, signIn }) => {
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
