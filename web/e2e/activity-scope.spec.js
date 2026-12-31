import { dialog, expect, test } from "./helpers.js";

test.use({ seed: "empty" });

const grid = (page) => page.getByRole("grid", { name: "Activity" });
const put = (path) => ({ kind: "put", path, content: { size: Buffer.byteLength(path), inline: Buffer.from(path).toString("base64") } });
const save = (client, drive, ...ops) => client.send("POST", `${drive.base}/commits`, {
  key: crypto.randomUUID(), session: "work", ops,
});

test("reviewing a file in a session keeps its ID, and Undo still starts with a complete save", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const { seq } = await save(client, drive, put("plan.txt"), put("receipt.txt"));
  const { id, rev } = await drive.stat("plan.txt");
  await save(client, drive, { kind: "move", id, base: rev, to: "kept.txt" }, put("plan.txt"));
  await save(client, drive, put("other.txt"));
  await signIn();
  await page.goto(drive.url("kept.txt", "activity"));
  await page.getByRole("link", { name: "View this file in the session" }).click();
  await expect(page).toHaveURL((url) => url.searchParams.get("file") === id && url.searchParams.get("session") === "work");
  await expect(page.locator(".activity-session").first()).toContainText("2 saves · 1 file");
  await page.getByRole("button", { name: "Files", exact: true }).click();
  await page.reload();
  await expect(grid(page)).toContainText("kept.txt");
  await expect(grid(page)).not.toContainText(/receipt.txt|plan.txt|other.txt/);
  await expect(page.getByRole("button", { name: /^Undo / })).toHaveCount(0);

  const requests = [];
  page.on("request", (request) => {
    if (request.url().endsWith(drive.base + "/undo")) requests.push(request.postDataJSON());
  });
  await page.getByRole("link", { name: `View commit ${seq}`, exact: true }).click();
  const detail = page.locator(".activity-detail");
  await expect(detail).toContainText("plan.txt");
  await expect(detail).toContainText("receipt.txt");
  await page.getByRole("button", { name: /^Undo / }).click();
  await expect(dialog(page)).toContainText("receipt.txt");
  await dialog(page).getByRole("button", { name: "Cancel" }).click();
  expect(requests[0]).toMatchObject({ dry_run: true, session: "work", seqs: [seq] });
  expect(requests.every((request) => request.dry_run)).toBe(true);
  await page.goBack();
  await expect(grid(page)).not.toContainText("other.txt");
  await page.getByRole("link", { name: "View full session" }).click();
  await expect(grid(page)).toContainText("other.txt");
  expect(await drive.paths()).toEqual(["kept.txt", "other.txt", "plan.txt", "receipt.txt"]);
});

test("a folder scope keeps the path filter, follows moves out and excludes similar names", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Team/": "", "Other/Team/": "" });
  await save(client, drive, put("Team/plan.txt"));
  const { id, rev } = await drive.stat("Team/plan.txt");
  await save(client, drive, { kind: "move", id, base: rev, to: "final.txt" });
  await save(client, drive, put("Other/Team/plan.txt"));
  await save(client, drive, put("Team/extra.txt"));
  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  await page.goto(drive.url("Team", "activity") + "?filter=plan");
  await grid(page).getByRole("row").filter({ hasText: "plan.txt" }).first().click();
  const scope = page.getByRole("link", { name: "View this folder in the session" });
  await expect(scope).toBeInViewport({ ratio: 1 });
  await scope.click();
  await expect(page).toHaveURL((url) => url.searchParams.get("folder") === "Team" && url.searchParams.get("filter") === "plan");
  await expect(page.locator(".activity-session").first()).toContainText("3 saves · 2 files");
  const activity = grid(page).getByRole("row").filter({ hasText: "Commit" });
  await expect(activity).toHaveCount(2);
  await expect(grid(page)).toContainText("final.txt");
  await expect(grid(page)).not.toContainText("extra.txt");
  await page.getByRole("searchbox", { name: /^Filter by path/ }).fill("");
  await expect(activity).toHaveCount(3);
  await page.reload();
  await expect(activity).toHaveCount(3);
  await page.getByRole("link", { name: "View full session" }).click();
  await expect(activity).toHaveCount(4);
});

test("a scoped session reaches the matching file past a page of unrelated changes", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  await save(client, drive, put("first.txt"));
  const { id } = await drive.stat("first.txt");
  const { seq } = await save(client, drive, ...Array.from({ length: 201 }, (_, i) => ({ kind: "mkdir", path: `batch-${i}` })));
  await signIn();
  const next = page.waitForRequest((request) => {
    const url = new URL(request.url());
    return url.pathname === drive.base + "/history" && url.searchParams.get("before") === String(seq);
  });
  await page.goto(drive.url("", "activity") + "?" + new URLSearchParams({ session: "work", file: id }));
  expect(new URL((await next).url()).searchParams.get("session")).toBe("work");
  await expect(grid(page)).toContainText("first.txt");
  await expect(grid(page)).not.toContainText("batch-");
  await page.goto(drive.url("", "activity") + "?session=work&file=gone");
  await expect(page.getByRole("heading", { name: "No matching changes" })).toBeVisible();
  await expect(page.getByRole("button", { name: /^Undo / })).toHaveCount(0);
});

test("a path search can follow the selected session without restricting the drive-wide finder", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  await save(client, drive, put("plan.txt"));
  await save(client, drive, put("other.txt"));
  await drive.write("plan-copy.txt", "Outside");
  await signIn();
  await page.goto(drive.url("", "activity") + "?filter=plan");
  await grid(page).getByRole("row").filter({ hasText: "plan.txt" }).click();
  await page.getByRole("link", { name: "View matching saves in the session" }).click();
  await expect(page).toHaveURL((url) => url.searchParams.get("session") === "work" && url.searchParams.get("filter") === "plan");
  await expect(grid(page)).toContainText("plan.txt");
  await expect(grid(page)).not.toContainText(/other.txt|plan-copy.txt/);
  await page.getByRole("searchbox", { name: /^Filter by path/ }).fill("");
  await expect(grid(page)).toContainText("other.txt");
  await expect(grid(page)).not.toContainText("plan-copy.txt");
});
