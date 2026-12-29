import { Client, expect, showFileMode, test } from "./helpers.js";

test("an Activity revision follows the file through renames beyond the first History page", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Monday\n" });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const first = await drive.stat("plan.txt");
  await bot.send("PUT", `${drive.base}/files/plan.txt?base=${first.rev}`, "Tuesday\n", { "Bonito-Session": "revise" });
  const { id, rev } = await drive.stat("plan.txt");
  for (let i = 0; i < 104; i++) await drive.write("plan.txt", `Later ${i}\n`);
  const rename = async (from, to) => {
    const current = await drive.stat(from);
    await drive.commit([{ kind: "move", id, base: current.rev, to }]);
  };
  await rename("plan.txt", "final.txt");
  await drive.write("plan.txt", "A different file\n");

  await signIn();
  await page.goto(`${drive.url("", "activity")}?item=group%2F${rev}`);
  const link = page.locator(".split-detail").getByRole("link", { name: "plan.txt", exact: true });
  await expect(link).toBeVisible();
  const reads = [];
  page.on("request", (request) => {
    const { pathname, searchParams } = new URL(request.url());
    if (pathname === drive.base + "/history" && searchParams.get("id") === id) reads.push([searchParams.get("before"), searchParams.get("limit")]);
  });
  await link.click();
  await expect(page).toHaveURL(`${drive.url("final.txt")}?v=${rev}`);
  const code = page.locator(".file-body .code");
  await expect(code).toHaveText("Tuesday\n");
  expect(reads).toEqual([[null, "100"], [String(rev + 1), "2"]]);
  await expect(page.getByRole("button", { name: "Edit", exact: true })).toHaveCount(0);
  await showFileMode(page, "Changes");
  await expect(page.locator(".diff .line.del .src")).toHaveText("Monday\n");
  await expect(page.locator(".diff .line.add .src")).toHaveText("Tuesday\n");
  await showFileMode(page, "Preview", "Changes");

  const history = page.getByRole("complementary", { name: "History" });
  await history.getByRole("button", { name: "Show older versions" }).click();
  await expect(history.locator('button[aria-current="true"]')).toContainText("Writer");
  await expect(code).toHaveText("Tuesday\n");
  await rename("final.txt", "published.txt");
  await expect(page).toHaveURL(`${drive.url("published.txt")}?v=${rev}`);
  await expect(code).toHaveText("Tuesday\n");
  await page.getByRole("button", { name: "Back to now" }).click();
  await expect(page).toHaveURL(drive.url("published.txt"));
  await expect(code).toHaveText("Later 103\n");
  expect(await drive.read("plan.txt")).toBe("A different file\n");
});

test("a revision from another file never falls through to the previous or latest content", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Before" });
  await drive.write("other.txt", "Unrelated");
  const { rev } = await drive.stat("other.txt");
  await drive.write("plan.txt", "Today");
  await signIn();
  await page.goto(`${drive.url("plan.txt")}?v=${rev}`);
  await expect(page.getByRole("heading", { name: "This version is unavailable" })).toBeVisible();
  await expect(page.locator(".file-body .code")).toHaveCount(0);
  await expect(page.getByRole("button", { name: /Restore this version|^Edit$/ })).toHaveCount(0);
  await page.getByRole("button", { name: "Back to now" }).click();
  await expect(page.locator(".file-body .code")).toHaveText("Today");
});
