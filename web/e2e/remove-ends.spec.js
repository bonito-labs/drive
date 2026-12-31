import { Client, dialog, expect, test } from "./helpers.js";

test.use({ seed: "empty" });

test("before an agent is removed, the page says which links, changes and invites end with it", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.md": "a", ...Object.fromEntries(Array.from({ length: 60 }, (_, i) => [`old/${i}.txt`, `${i}`])) });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  await client.send("POST", "/v1/tokens", { label: "Idle", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const { id, rev } = await drive.stat("old");
  await expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops: [{ kind: "delete", id, base: rev }] })).rejects.toThrow(/held/);

  await signIn();
  await page.goto(drive.url("", "access"));
  const remove = (name) => page.getByRole("button", { name, exact: true }).click();
  const cancel = () => dialog(page).getByRole("button", { name: "Cancel" }).click();
  await remove("Remove Helper");
  await expect(dialog(page)).toContainText("What it saved stays.");
  await expect(dialog(page)).toContainText("Also ends: 1 change waiting for your answer.");
  await cancel();
  expect((await client.send("GET", `${drive.base}/holds`)).holds).toHaveLength(1);
  await remove("Remove Idle");
  await expect(dialog(page)).toContainText("Nothing else stops working.");
  await expect(dialog(page).locator("p")).toHaveCount(2);
  await cancel();

  // Invites and links end with the browser they were made in.
  await page.evaluate(async (base) => {
    const headers = { "Content-Type": "application/json", "Bonito-Console": "1" };
    for (const [what, body] of [["invites", { role: "viewer" }], ["links", { path: "a.md" }], ["links", { path: "old/1.txt" }]]) {
      await fetch(`${base}/${what}`, { method: "POST", headers, body: JSON.stringify(body) });
    }
  }, drive.base);
  await remove("Sign out here (this browser)");
  await expect(dialog(page)).toContainText("Also ends: 1 open invite, 2 file links.");
});
