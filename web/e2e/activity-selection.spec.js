import { Client, expect, test } from "./helpers.js";

async function writer(client, drive, label) {
  const { secret } = await client.send("POST", "/v1/tokens", { label, kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  return (path, session) => bot.send("PUT", `${drive.base}/files/${path}?base=0`, label, { "Bonito-Session": session });
}

test("the newest change stays open while other work arrives", async ({ client, page, signIn }) => {
  const drive = await client.drive();
  const [one, two] = [await writer(client, drive, "Bot1"), await writer(client, drive, "Bot2")];
  await one("first.md", "s1");
  await signIn();
  await page.goto(drive.url("", "activity"));
  const heading = page.locator(".split-detail").getByRole("heading");
  await expect(heading).toContainText("Bot1");
  await two("second.md", "s2");
  const rows = page.getByRole("row").filter({ hasText: "Added" });
  await expect(rows.first()).toContainText("second.md");
  await expect(heading).toContainText("Bot1");
  await one("third.md", "s1");
  await expect(rows.first()).toContainText("2 files");
  await expect(rows).toHaveCount(2);
  await expect(page.locator(".split-detail").getByRole("link", { name: "third.md" })).toBeVisible();
});

test("Back from a file and reload return to the chosen change", async ({ client, page, signIn }) => {
  const drive = await client.drive();
  const first = await writer(client, drive, "Bot0");
  const last = await writer(client, drive, "Bot2");
  await first("docs/index.md", "start");
  await last("docs/other.md", "finish");
  await signIn();
  await page.goto(drive.url("docs", "activity"));
  const added = page.getByRole("row").filter({ hasText: "Added index.md" });
  await added.click();
  const detail = page.locator(".split-detail");
  await detail.getByRole("link", { name: "index.md" }).click();
  await expect(page).toHaveURL(/\/files\/.*\/docs\/index\.md\?v=/);
  await page.goBack();
  const check = async () => {
    await expect(detail.getByRole("heading")).toContainText("Bot0");
    await expect(added).toHaveAttribute("aria-selected", "true");
    await expect(page).toHaveURL(/\/docs\?item=group%2F\d+$/);
  };
  await check();
  await page.reload();
  await check();
  await page.getByRole("combobox", { name: "Show changes by" }).selectOption({ label: "Bot2 (for you)" });
  await expect(page).toHaveURL(drive.url("docs", "activity"));
  await expect(detail.getByRole("heading")).toContainText("Bot2");
});

test("a link reveals a change beyond the first page", async ({ client, page, signIn }) => {
  const drive = await client.drive({ "first.md": "first" });
  const { changes } = await client.send("GET", `${drive.base}/history`);
  const add = await writer(client, drive, "Writer");
  for (let i = 0; i < 205; i++) await add(`${i}.md`, `session-${i}`);
  await signIn();
  await page.goto(`${drive.url("", "activity")}?item=group%2F${changes[0].seq}`);
  await expect(page.locator(".split-detail").getByRole("link", { name: "first.md" })).toBeVisible();
  await expect(page.getByRole("row", { selected: true }).filter({ hasText: "Added first.md" })).toBeInViewport();
});

test("a missing change never offers to undo a different one", async ({ client, page, signIn }) => {
  const drive = await client.drive({ "other.md": "other" });
  await signIn();
  await page.goto(`${drive.url("", "activity")}?item=group%2F999999`);
  await expect(page.getByRole("row").filter({ hasText: "Added other.md" })).toBeVisible();
  await expect(page.locator(".split-detail")).toContainText("This change is unavailable");
  await expect(page.getByRole("button", { name: /^Undo/ })).toHaveCount(0);
  await page.getByRole("row").filter({ hasText: "Added other.md" }).click();
  await expect(page.locator(".split-detail").getByRole("link", { name: "other.md" })).toBeVisible();
});
