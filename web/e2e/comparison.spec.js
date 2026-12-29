import { dialog, expect, showFileMode, test } from "./helpers.js";

test("a comparison cut inside a line says nothing about the file's final newline", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const text = "abcdefghijklmn\r\n".repeat(33000);
  await drive.write("input.txt", text);
  const { id, rev } = await drive.stat("input.txt");
  await client.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), reads: [{ id, rev }],
    ops: [{ kind: "put", path: "result.txt", content: { size: 1, inline: "YQ==" } }],
  });
  await drive.write("input.txt", "X" + text);
  await signIn();
  await page.goto(drive.url("input.txt"));
  await showFileMode(page, "Changes");
  const summary = page.locator(".diff-sum");
  await expect(summary).toContainText("Only the start");
  await expect(summary).not.toContainText("newline");
  await expect(summary.locator(".plus, .minus")).toHaveCount(0);
  await page.goto(drive.url("result.txt"));
  await page.getByRole("button", { name: "See what changed" }).click();
  await expect(dialog(page)).toContainText("Only the start");
  await expect(dialog(page)).not.toContainText("newline");
});

test("changes show a line ending edit and keep joined emoji together", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "team.txt": "Team\r\nWelcome our new member 👩\u200D💻\r\nDone\n" });
  await drive.write("team.txt", "Team\r\nWelcome our new member 👨\u200D💻\nDone\n");
  await signIn();
  await page.goto(drive.url("team.txt"));
  await showFileMode(page, "Changes");
  await expect(page.locator(".diff .line.add .src")).toContainText("Welcome");
  await expect(page.locator(".diff .unseen")).toHaveCount(0);
  await expect(page.locator(".diff-sum")).toContainText("Some line endings changed.");
  await expect(page.locator(".diff .line.add mark")).toHaveText("👨\u200D💻");
});

test("equal starts do not prove that the complete texts are the same", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const start = "a line of the log\n".repeat(32000);
  await drive.write("orders.txt", start + "quantity 400\n");
  await drive.write("orders.txt", start + "quantity 1400\n");
  await signIn();
  await page.goto(drive.url("orders.txt"));
  await showFileMode(page, "Changes");
  await expect(page.locator(".diff-sum")).toContainText("Only the start");
  await expect(page.getByText("The text is the same", { exact: true })).toHaveCount(0);
  await expect(page.getByText("The parts shown are the same", { exact: true })).toBeVisible();
});
