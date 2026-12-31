import { dialog, expect, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

const grid = (page) => page.getByRole("grid", { name: "Activity" });
const put = (path) => ({ kind: "put", path, content: { size: Buffer.byteLength(path), inline: Buffer.from(path).toString("base64") } });
const save = (client, drive, session, ...ops) => client.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), session, ops });

test("pasting a session ID preserves its spaces through review and Undo", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const session = " team ";
  await save(client, drive, "team", put("short.txt"));
  const { seq } = await save(client, drive, session, put("exact.txt"));
  await signIn();
  await page.goto(drive.url("", "activity"));
  await page.getByRole("searchbox", { name: "Filter by path or session" }).fill(session);
  await expect(grid(page).getByRole("row")).toHaveCount(2);
  await expect(grid(page)).toContainText("exact.txt");
  await page.getByRole("link", { name: "View full session" }).click();
  await expect(page).toHaveURL((url) => url.searchParams.get("session") === session);
  await expect(grid(page)).toContainText("exact.txt");
  await expect(grid(page)).not.toContainText("short.txt");
  await page.reload();
  await expect(page.locator(".activity-session b")).toHaveJSProperty("textContent", session);

  const requests = [];
  page.on("request", (request) => {
    if (request.url().endsWith(drive.base + "/undo")) requests.push(request.postDataJSON());
  });
  await page.getByRole("button", { name: /^Undo / }).click();
  await expect(dialog(page).getByRole("listitem")).toHaveText(["exact.txt"]);
  expect(requests.every((request) => request.dry_run && request.session === session)).toBe(true);
  await dialog(page).getByRole("button", { name: "Undo", exact: true }).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(requests.filter((request) => !request.dry_run)).toEqual([
    expect.objectContaining({ session, seqs: [seq], review: expect.stringMatching(/./) }),
  ]);
  expect(await drive.paths()).toEqual(["short.txt"]);
});

test("Back from the full session remembers the file after its old name is reused", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const { seq } = await save(client, drive, "work", put("plan.txt"));
  const { id, rev } = await drive.stat("plan.txt");
  await save(client, drive, "work", put("other.txt"));
  await signIn();
  const scoped = drive.url("plan.txt", "activity");
  await page.goto(scoped + "?filter=plan");
  await page.getByRole("link", { name: "View full session" }).click();
  await expect(grid(page)).toContainText("other.txt");
  await drive.commit([{ kind: "move", id, base: rev, to: "kept.txt" }]);
  await drive.write("plan.txt", "Replacement");
  await page.goBack();
  await expect(page).toHaveURL(`${scoped}?item=group%2F${seq}&filter=plan`);
  const original = async () => {
    await expect(page.getByRole("status").filter({ hasText: "Only" })).toContainText("Only kept.txt");
    await expect(page.locator(".activity-detail .line.add .src")).toHaveText("plan.txt");
    await expect(grid(page)).not.toContainText("other.txt");
  };
  await original();
  await page.reload();
  await original();
});

test("a session with no saves in this folder can still be opened by its ID", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  await save(client, drive, "other", put("Team/plan.txt"));
  await save(client, drive, "Review 7", put("outside.txt"));
  await signIn();
  await page.goto(drive.url("Team", "activity"));
  const field = page.getByRole("searchbox", { name: "Filter by path or session" });
  await field.fill("Review 7");
  await page.getByRole("link", { name: "Open as session ID" }).click();
  await expect(page).toHaveURL((url) => url.searchParams.get("session") === "Review 7");
  await expect(grid(page)).toContainText("outside.txt");
  await page.goBack();
  await expect(field).toHaveValue("Review 7");
  await page.getByRole("link", { name: "Show everything" }).click();
  await field.fill("nothing like this");
  await expect(page.getByRole("heading", { name: "No matching changes" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Open as session ID" })).toHaveCount(0);
});
