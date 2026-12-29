import { Client, drivesNav, expect, test, toast } from "./helpers.js";

// A server of its own: past six drives the sidebar does not list them.
test.use({
  seed: "empty",
  client: async ({ viewerServer }, use) => use(new Client(viewerServer)),
});

test("a drive that is not open says how much waits in it", async ({ page, client, signIn }) => {
  const quiet = await client.drive({ "a.md": "a" });
  const busy = await client.drive(Object.fromEntries(Array.from({ length: 60 }, (_, i) => [`old/${i}.txt`, `${i}`])));
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper", kind: "agent", grants: [{ drive: busy.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const { id, rev } = await busy.stat("old");
  await expect(bot.send("POST", `${busy.base}/commits`, { key: crypto.randomUUID(), ops: [{ kind: "delete", id, base: rev }] })).rejects.toThrow(/held/);
  await signIn();
  await page.goto(quiet.url());
  const other = drivesNav(page).getByRole("link", { name: busy.name });
  await expect(other).toHaveAccessibleName(`${busy.name} 1 waiting`);
  await expect(drivesNav(page).getByRole("link", { name: /^Needs you/ })).toHaveCount(0);
  await other.click();
  await expect(other).toHaveAccessibleName(busy.name);
  await drivesNav(page).getByRole("link", { name: "Needs you 1 waiting" }).click();
  await page.getByRole("button", { name: "Keep the files" }).click();
  await expect(toast(page, "The files are kept.")).toBeVisible();
  const asked = page.waitForResponse((answer) => answer.url().endsWith(`${busy.base}/drafts`));
  await drivesNav(page).getByRole("link", { name: quiet.name }).click();
  await expect(page.getByRole("link", { name: "a.md" }).first()).toBeVisible();
  await asked;
  await expect(other).toHaveAccessibleName(busy.name);
});
