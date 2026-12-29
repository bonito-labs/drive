import { Client, expect, test } from "./helpers.js";

test("a pasted session finds saves across the drive and follows a file through a rename", async ({ client, page, signIn }) => {
  const drive = await client.drive({ "Team/start.md": "Outside the session" });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const agent = new Client({ url: client.url, token: secret });
  const session = { "Bonito-Session": "review/plan+draft" };
  await agent.send("PUT", `${drive.base}/files/Team/plan.md?base=0`, "First", session);
  const plan = await drive.stat("Team/plan.md");
  await agent.send("PUT", `${drive.base}/files/other.md?base=0`, "Other task", { "Bonito-Session": "different" });
  await agent.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), ops: [{ kind: "move", id: plan.id, base: plan.rev, to: "moved.md" }],
  }, session);
  await agent.send("PUT", `${drive.base}/files/Team/plan.md?base=0`, "Replacement", session);

  await signIn();
  await page.goto(drive.url("Team", "activity"));
  await page.getByRole("button", { name: "Find session by ID" }).click();
  await page.getByRole("textbox", { name: "Session ID" }).fill(session["Bonito-Session"]);
  await page.getByRole("button", { name: "View session" }).click();
  const summary = page.locator(".activity-session").filter({ has: page.getByRole("link", { name: "All activity" }) });
  await expect(summary).toContainText("3 saves · 2 files");
  await page.getByRole("button", { name: "Files", exact: true }).click();
  const rows = page.getByRole("grid", { name: "Activity" }).getByRole("row");
  await expect(rows.filter({ hasText: "moved.md" })).toContainText("2 saves");
  await expect(rows.filter({ hasText: "plan.md" })).toContainText("1 save");
  await expect(rows.filter({ hasText: "other.md" })).toHaveCount(0);
  await page.reload();
  await expect(summary).toContainText(session["Bonito-Session"]);
  await expect(rows.filter({ hasText: "moved.md" })).toContainText("2 saves");
  await page.getByRole("link", { name: "All activity" }).click();
  await expect(rows.filter({ hasText: "other.md" })).toBeVisible();
});
