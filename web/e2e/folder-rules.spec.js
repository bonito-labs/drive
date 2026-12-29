import { expect, forgive, test } from "./helpers.js";

test.use({ seed: "empty" });

const section = (page, drive) => page.getByRole("region", { name: `Folder rules for ${drive.name}` });

test("a viewer sees the shared rules and their own read-only limit", async ({ page, server, problems }) => {
  await page.goto(server.viewer_signin);
  await page.getByRole("link", { name: "Agents and devices" }).click();
  const rules = section(page, { name: "Field notes" });
  await expect(rules).toContainText("You have read-only access to this drive.");
  const summary = rules.getByText("Instructions and settings · agents and sandboxes need approval");
  await expect(summary).toBeVisible();
  await expect(rules.getByRole("listitem")).toHaveCount(0);
  await summary.press("Enter");
  await expect(rules.getByRole("listitem")).toContainText(/Agents and sandboxes.*Needs approval/);
  await rules.getByText("How rules work").click();
  await expect(rules.getByText(/A person must approve/)).toBeVisible();
  await expect(rules.getByText(/A move or rename/)).toBeVisible();
  forgive(problems);
});

test("an agent's kind and full read-only folder stay visible beside the rules", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const folder = "Research/" + "Archive".repeat(12);
  await signIn();
  await page.route("**/v1/tokens", (route) => route.fulfill({ json: { tokens: [
    { id: "runner", label: "Build runner", kind: "sandbox", grants: [{ drive: drive.id, folder, write: false }] },
    { id: "writer", label: "Copy editor", kind: "agent" },
  ] } }));
  await page.goto(drive.url("", "access"));
  const agents = page.getByRole("list", { name: "Agents" });
  const runner = agents.getByRole("listitem").filter({ hasText: "Build runner" });
  await expect(runner.getByText("Sandbox", { exact: true })).toBeVisible();
  await expect(agents.getByText("Agent", { exact: true })).toBeVisible();
  const scope = runner.getByText(`${drive.name}/${folder}, read only`);
  await expect(scope).toBeVisible();
  for (const width of [1120, 720, 640]) {
    await page.setViewportSize({ width, height: 780 });
    expect(await scope.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    expect(await agents.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  }
});

test("the drive's rules show who, where, which actions and what happens, in order", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const { always } = await client.send("PUT", `${drive.base}/rules`, { rev: 0, rules: [
    { id: "free", who: ["sandbox"], where: ["scratch/"] },
    { id: "own", name: "Review notes", who: ["agent"], where: ["notes/", "*.md"], what: ["create", "edit"], effect: "propose" },
    { id: "own", who: ["device"], where: ["log.txt"], what: ["append"], effect: "hold" },
    { id: "never-delete" },
    { id: "steering-off" },
  ] });
  await signIn();
  const calls = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname.endsWith("/rules")) calls.push(request.method());
  });
  await page.goto(drive.url());
  await page.getByRole("link", { name: "Agents and devices" }).click();
  const rules = section(page, drive);
  await expect(rules).toContainText("first matching rule");
  await expect(rules).toContainText("write access");
  const rows = rules.getByRole("listitem");
  await expect(rows).toHaveCount(5);
  await expect(rows.nth(0)).toContainText(/scratch\/.*Sandboxes.*All changes.*Allowed/);
  await expect(rows.nth(1)).toContainText(/notes\/.*\*\.md.*Review notes.*Agents.*Create, edit.*Draft for review/);
  await expect(rows.nth(2)).toContainText(/log\.txt.*People.*Append.*Needs approval/);
  await expect(rows.nth(3)).toContainText(/Whole drive.*Agents and sandboxes.*Delete.*Blocked/);
  await expect(rows.nth(4)).toContainText(/Instructions and settings.*Agents.*Allowed/);
  await expect(rows.nth(4)).not.toContainText("Whole drive");
  await rules.getByText("Built-in rule for instructions and settings", { exact: true }).press("Enter");
  await expect(rows).toHaveCount(6);
  await expect(rules.getByRole("list", { name: "Built-in rules in order" })).toHaveAttribute("start", "6");
  await expect(rows.last()).toContainText(/Instructions and settings.*Built-in.*Sandboxes.*Needs approval/);
  const disclosure = rows.nth(4).locator("summary");
  await disclosure.press("Enter");
  await expect(rows.nth(4).locator("code")).toHaveText(always[0].where);
  expect([...new Set(calls)]).toEqual(["GET"]);
});

test("the built-in rule follows sharing changes when the person returns", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  await signIn();
  await page.goto(drive.url("", "access"));
  const rules = section(page, drive);
  const row = rules.getByRole("listitem");
  const summary = rules.locator(".built-in > summary");
  await expect(summary).toHaveText("Instructions and settings · sandboxes need approval");
  await summary.click();
  await expect(row).toContainText(/Built-in.*Sandboxes.*Needs approval/);
  await expect(row).not.toContainText("Agents and sandboxes");
  await client.send("POST", `${drive.base}/invites`, { role: "viewer" });
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(summary).toHaveText("Instructions and settings · agents and sandboxes need approval");
  await expect(row).toContainText(/Built-in.*Agents and sandboxes.*Needs approval/);
});

test("a failed read offers a retry and never claims changes are allowed", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive();
  const path = "long".repeat(32) + "/";
  await client.send("PUT", `${drive.base}/rules`, { rev: 0, rules: [{ id: "read-only", where: [path] }] });
  await page.setViewportSize({ width: 640, height: 780 });
  await signIn();
  await page.goto(drive.url("", "access"));
  const rules = section(page, drive);
  await expect(rules.getByText(path)).toBeVisible();
  problems.allow(/status of 500 .*\/rules/);
  await page.route("**/rules", (route) => route.fulfill({ status: 500 }), { times: 1 });
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(rules.getByRole("alert")).toBeVisible();
  await expect(rules.getByRole("listitem")).toHaveCount(0);
  await expect(rules).not.toContainText(/allowed/i);
  await expect(page.getByRole("button", { name: "Connect an agent" })).toBeVisible();
  await rules.getByRole("button", { name: "Try again" }).click();
  await expect(rules.getByText(path)).toBeVisible();
  await rules.getByText("Built-in rule for instructions and settings", { exact: true }).click();
  await rules.getByText("Instructions and settings", { exact: true }).click();
  await expect(rules.getByText("AGENTS.md", { exact: true })).toBeVisible();
  expect(await rules.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});
