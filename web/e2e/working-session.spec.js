import { Client, expect, test } from "./helpers.js";

test.use({ seed: "empty" });

const grid = (page) => page.getByRole("grid", { name: "Activity" });
const working = (page) => grid(page).getByRole("row").filter({ has: page.locator(".live") });
const detail = (page) => page.locator(".split-detail");
const saves = (page) => detail(page).getByRole("link", { name: "View saves", exact: true });

async function setup(client) {
  const drive = await client.drive();
  const { secret, info } = await client.send("POST", "/v1/tokens", {
    label: "Print assistant", kind: "agent", grants: [{ drive: drive.id, write: true }],
  });
  const agent = new Client({ url: client.url, token: secret });
  const add = (path, session, base = drive.base) =>
    agent.send("PUT", `${base}/files/${path}?base=0`, "Printed by this agent", session ? { "Bonito-Session": session } : {});
  return { drive, add, agent, id: info.id };
}

test("Working now opens just the latest session and Back restores the agent", async ({ page, client, signIn }) => {
  const { drive, add, id } = await setup(client);
  const session = "order/1187+proof";
  await add("earlier.txt", "another");
  await add("order.txt", session);
  await add("proof.txt", session);
  await drive.write("outside.txt", "An unrelated change");
  await signIn();
  const url = drive.url("", "activity");
  await page.goto(url);
  await page.getByRole("combobox", { name: "Show changes by" }).selectOption({ label: "All agents" });
  await working(page).click();
  await expect(detail(page).getByRole("listitem")).toHaveCount(3);
  await expect(detail(page)).toContainText("Latest session " + session);
  const writes = [];
  page.on("request", (req) => {
    if (req.method() !== "GET" && req.url().includes(drive.base)) writes.push(req.method());
  });
  await page.setViewportSize({ width: 640, height: 400 });
  await expect(saves(page)).toBeInViewport({ ratio: 1 });
  await expect(detail(page).getByRole("heading", { name: "Recent files" })).toBeVisible();
  await saves(page).press("Enter");
  await expect(page).toHaveURL(url + "?" + new URLSearchParams({ session }));
  await expect(page.getByRole("status").filter({ hasText: "2 saves" })).toContainText("2 files");
  await expect(grid(page)).toContainText("proof.txt");
  await expect(grid(page)).toContainText("order.txt");
  await expect(grid(page)).not.toContainText("earlier.txt");
  await expect(grid(page)).not.toContainText("outside.txt");
  await page.goBack();
  await expect(page).toHaveURL(url);
  await expect(working(page)).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("combobox", { name: "Show changes by" }).locator(":checked")).toHaveText("All agents");
  await expect(saves(page)).toBeVisible();
  expect(await page.evaluate(() => JSON.stringify(history.state))).not.toContain(id);
  expect(writes).toEqual([]);
  await page.goForward();
  await expect(grid(page)).toContainText("proof.txt");
  await page.getByRole("link", { name: "All activity" }).click();
  await expect(grid(page)).toContainText("outside.txt");
  await expect(working(page)).not.toHaveAttribute("aria-selected", "true");
});

test("an agent without a session and an agent in a draft keep their own context", async ({ page, client, signIn }) => {
  const { drive, add } = await setup(client);
  await add("unlabelled.txt");
  const draft = await client.send("POST", `${drive.base}/drafts`, { name: "Checklist" });
  await add("draft.txt", "draft-session", "/v1/drives/" + draft.id);
  await signIn();
  await page.goto(drive.url("", "activity"));
  await working(page).filter({ hasText: "unlabelled.txt" }).click();
  await expect(detail(page).getByRole("link", { name: "unlabelled.txt" })).toBeVisible();
  await expect(saves(page)).toHaveCount(0);
  await working(page).filter({ hasText: "draft.txt" }).click();
  await expect(detail(page).getByRole("link", { name: "Checklist" })).toBeVisible();
  await expect(saves(page)).toHaveCount(0);
  await expect(detail(page).getByRole("link", { name: "draft.txt" })).toHaveCount(0);
});

test("a recent file still opens the original between live updates", async ({ page, client, signIn }) => {
  const { drive, add } = await setup(client);
  await add("order.txt", "job");
  const { id, rev } = await drive.stat("order.txt");
  // Keep the name that was on screen before the move.
  const snapshot = await client.send("GET", drive.base + "/live");
  await page.route("**/live", (route) => route.fulfill({ json: snapshot }));
  await signIn();
  await page.goto(drive.url("", "activity"));
  await working(page).click();
  const link = detail(page).getByRole("link", { name: "order.txt" });
  await expect(link).toBeVisible();
  const target = await link.evaluate((a) => a.href);
  await drive.commit([{ kind: "move", id, base: rev, to: "print-order.txt" }]);
  await drive.write("order.txt", "Another person's template");
  const tab = await page.context().newPage();
  try {
    await tab.goto(target);
    await expect(tab.locator(".file-body .code")).toHaveText("Printed by this agent");
    await tab.reload();
    await expect(tab.locator(".file-body .code")).toHaveText("Printed by this agent");
    await tab.goto(drive.url("order.txt"));
    await expect(tab.locator(".file-body .code")).toHaveText("Another person's template");
  } finally {
    await tab.close();
  }
  await link.click();
  await expect(page).toHaveURL(drive.url("print-order.txt"));
  await expect(page.getByText("Printed by this agent", { exact: true })).toBeVisible();
  await page.goBack();
  await expect(working(page)).toHaveAttribute("aria-selected", "true");
  await expect(link).toBeVisible();
});

test("a deletion from Working now opens the matching copy in Trash", async ({ page, client, signIn }) => {
  const { drive, agent } = await setup(client);
  const path = "plan.txt";
  await drive.write(path, "The first plan");
  const { id, rev } = await drive.stat(path);
  const { results } = await agent.send("POST", drive.base + "/commits", {
    key: crypto.randomUUID(), ops: [{ kind: "delete", id, base: rev }],
  }, { "Bonito-Session": "cleanup" });
  await drive.write(path, "A second plan");
  const next = await drive.stat(path);
  await drive.commit([{ kind: "delete", id: next.id, base: next.rev }]);
  await signIn();
  await page.goto(drive.url("", "activity"));
  await working(page).click();
  await detail(page).getByRole("link", { name: path }).click();
  await expect(page).toHaveURL(drive.url("", "trash") + `?item=${id}&rev=${results[0].entry.rev}`);
  await expect(detail(page)).toContainText("The first plan");
  await page.goBack();
  await expect(working(page)).toHaveAttribute("aria-selected", "true");
  await expect(saves(page)).toBeVisible();
});
