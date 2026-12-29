import { Client, Drive, expect, test } from "./helpers.js";

test.use({ seed: "empty" });

async function proofreader(client, drive) {
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Proofreader", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  return new Client({ url: client.url, token: secret });
}

async function draft(by, drive) {
  const { id, name } = await by.send("POST", `${drive.base}/drafts`, { name: "Sampling plan" });
  const work = new Drive(by, id, name);
  await work.write("plan.txt", "Add pH.\n");
  return work;
}

// In a narrow window the detail pane can be only 219px wide.
async function fits(page) {
  const detail = page.locator(".needs-detail");
  await expect(detail.locator(".bar-about p")).toBeInViewport();
  expect(await detail.evaluate((node) => [...node.querySelectorAll(".bar, .bar-title, .bar-about p, .review-tools, .detail-body, .decide, button")]
    .filter((item) => item.scrollWidth > item.clientWidth + 1 || item.getBoundingClientRect().right > innerWidth + 1)
    .map((item) => item.textContent.slice(0, 30)))).toEqual([]);
}

test("one change needs an explicit decision, without an extra checkbox", async ({ page, client, signIn, browserName }) => {
  const drive = await client.drive({ "plan.txt": "Check salinity.\n" });
  const work = await draft(client, drive);
  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  const writes = [];
  page.on("request", (request) => {
    if (request.url().startsWith(client.url + "/v1/drives/") && request.method() !== "GET") writes.push(request.url());
  });
  await page.goto(drive.url(work.id, "drafts"));
  const review = page.getByRole("region", { name: "Review of Sampling plan" });
  await expect(review.getByText("1 change", { exact: true })).toBeVisible();
  await expect(review.getByRole("checkbox")).toHaveCount(0);
  await expect(review.getByRole("region", { name: "Changed plan.txt" })).toContainText("Add pH.");
  await expect(review.getByRole("button", { name: "Ask for review" })).toBeVisible();
  await expect(review).toBeFocused();
  await page.keyboard.press("Enter");
  const accept = review.getByRole("button", { name: "Accept change" });
  for (let i = 0; i < 6 && !await accept.evaluate((el) => el === document.activeElement); i++) {
    await page.keyboard.press(browserName === "webkit" ? "Alt+Tab" : "Tab");
  }
  await expect(accept).toBeFocused();
  await fits(page);
  expect(writes).toEqual([]);
  expect(await drive.read("plan.txt")).toBe("Check salinity.\n");
  await page.keyboard.press("Enter");
  await expect(page.getByText("1 change accepted.")).toBeVisible();
  expect(writes).toEqual([client.url + work.base + "/accept"]);
  expect(await drive.read("plan.txt")).toBe("Add pH.\n");
});

test("an excluded last change stays a choice after accepting the rest and refreshing", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Check salinity.\n" });
  const work = await draft(client, drive);
  await work.write("equipment.txt", "Bring a meter.\n");
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  const review = page.getByRole("region", { name: "Review of Sampling plan" });
  const choose = review.getByRole("checkbox", { name: "Choose plan.txt" });
  const refresh = review.getByRole("button", { name: "Show the new one" });
  await choose.uncheck();
  await review.getByRole("button", { name: "Accept 1" }).click();
  await refresh.click();
  await expect(review.getByRole("checkbox")).toHaveCount(1);
  await expect(choose).not.toBeChecked();
  await expect(review.getByText("0 of 1 chosen")).toBeVisible();
  await expect(review.getByRole("button", { name: "Accept 0" })).toBeDisabled();
  await work.write("plan.txt", "Add a second sample.\n");
  await refresh.click();
  await expect(review.locator(".line.add")).toContainText("Add a second sample.");
  await expect(choose).not.toBeChecked();
  await choose.press("Space");
  await expect(choose).toBeChecked();
  await expect(choose).toBeFocused();
  await expect(review.getByText("1 change", { exact: true })).toBeVisible();
  await expect(review.getByRole("button", { name: "Accept change" })).toBeEnabled();
  await page.keyboard.press("Space");
  await expect(review.getByRole("button", { name: "Accept 0" })).toBeDisabled();
  expect(await drive.read("plan.txt")).toBe("Check salinity.\n");
  expect(await drive.read("equipment.txt")).toBe("Bring a meter.\n");
});

test("an exclusion survives a partial acceptance and a later revision resets the selection", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Check salinity.\n" });
  const work = await draft(client, drive);
  await work.write("equipment.txt", "Bring a meter.\n");
  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  await page.goto(drive.url("", "needs"));
  const row = page.getByRole("row").filter({ hasText: "Sampling plan" });
  const choose = page.getByRole("checkbox", { name: "Choose plan.txt" });
  const trash = page.getByRole("link", { name: "Trash", exact: true });
  await row.click();
  await choose.uncheck();
  await page.getByRole("button", { name: "Accept 1" }).click();
  await expect(page.getByText("1 change accepted.")).toBeVisible();
  await trash.click();
  await page.goBack();
  await expect(page.getByText("0 of 1 chosen")).toBeVisible();
  await expect(choose).not.toBeChecked();
  await expect(page.getByRole("button", { name: "Accept 0" })).toBeDisabled();
  await choose.check();
  await trash.click();
  await page.goBack();
  await expect(choose).toBeChecked();
  await expect(page.getByRole("button", { name: "Accept change" })).toBeEnabled();
  await trash.click();
  await expect(row).toHaveCount(0);
  await work.write("plan.txt", "Test a second sample.\n");
  await page.goBack();
  await expect(page.locator(".line.add")).toContainText("Test a second sample.");
  await expect(choose).not.toBeChecked();
  await expect(page.getByRole("button", { name: "Accept 0" })).toBeDisabled();
  await fits(page);
  expect(await drive.read("plan.txt")).toBe("Check salinity.\n");
});

test("a lone conflict keeps the disabled choice and both ways to resolve it", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Check salinity.\n" });
  const work = await draft(client, drive);
  await drive.write("plan.txt", "Record temperature.\n");
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  const review = page.getByRole("region", { name: "Review of Sampling plan" });
  await expect(review.getByRole("checkbox", { name: "Choose plan.txt" })).toBeDisabled();
  await expect(review.getByText("0 of 1 chosen")).toBeVisible();
  await expect(review.getByRole("button", { name: "Accept 0" })).toBeDisabled();
  await expect(review.getByRole("button", { name: "Use the draft's" })).toBeEnabled();
  await expect(review.getByRole("button", { name: "Use the drive's" })).toBeEnabled();
  expect(await drive.read("plan.txt")).toBe("Record temperature.\n");
});

test("a short review keeps the request and selection in sight while tools open and close", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Check salinity.\n", "retired.txt": "Old plan" });
  const agent = await proofreader(client, drive);
  const work = await draft(agent, drive);
  await work.write("equipment.txt", "Bring a meter.\n");
  await work.commit([{ kind: "delete", path: "retired.txt", base: (await work.stat("retired.txt")).rev }]);
  const { seq, round } = await agent.send("GET", `${work.base}/review`);
  await agent.send("POST", `${work.base}/ask`, { seq, round });
  await page.setViewportSize({ width: 641, height: 638 });
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  const review = page.getByRole("region", { name: "Review of Sampling plan" });
  await expect(review).toContainText("Proofreader asked for a review");
  await fits(page);
  await expect(review.locator(".actor")).toHaveCount(1);
  const tools = review.getByRole("button", { name: "Review tools" });
  const filter = review.getByRole("searchbox", { name: "Filter by path" });
  await expect(tools).toHaveAttribute("title", "Review tools");
  await expect(tools).toHaveAttribute("aria-expanded", "false");
  await expect(filter).toBeHidden();
  await expect(review.getByRole("button", { name: "Mark reviewed" })).toHaveCount(0);
  await expect(review.getByText(/1 deletion/)).toBeInViewport();
  await review.getByRole("checkbox", { name: "Choose retired.txt" }).uncheck();
  await expect(review.getByText(/1 deletion/)).toHaveCount(0);
  await review.getByRole("checkbox", { name: "Choose plan.txt" }).uncheck();
  await tools.press("Enter");
  await expect(tools).toHaveAttribute("aria-expanded", "true");
  await expect(filter).toBeFocused();
  await filter.fill("equipment");
  await expect(review.getByRole("checkbox", { name: "Choose equipment.txt" })).toBeChecked();
  await expect(review.getByText("1 of 3 chosen")).toBeVisible();
  await expect(review.getByRole("button", { name: "Accept 1" })).toBeDisabled();
  await expect(review.getByRole("checkbox", { name: "Choose all" })).toBeDisabled();
  await fits(page);
  await filter.press("Escape");
  await expect(filter).toHaveValue("");
  await filter.press("Escape");
  await expect(tools).toBeFocused();
  await expect(tools).toHaveAttribute("aria-expanded", "false");
  await expect(filter).toBeHidden();
  await expect(review.getByRole("checkbox", { name: "Choose plan.txt" })).not.toBeChecked();
  await expect(review.getByRole("button", { name: "Accept 1" })).toBeEnabled();
  expect((await drive.paths()).sort()).toEqual(["plan.txt", "retired.txt"]);
});

test("a held delete calls out other writes before the list, even in a narrow pane", async ({ page, client, signIn }) => {
  const files = Object.fromEntries(Array.from({ length: 30 }, (_, i) => [`old/${i}.txt`, "x"]));
  const drive = await client.drive({ ...files, "keep.txt": "k" });
  const agent = await proofreader(client, drive);
  const { seq } = await client.send("GET", drive.base);
  await expect(agent.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops: [
    { kind: "delete", path: "old", base: seq },
    { kind: "put", path: "plan.txt", content: { inline: "eA==", size: 1 } },
  ] })).rejects.toThrow(/held/);
  await page.setViewportSize({ width: 641, height: 638 });
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByRole("button", { name: "Allow all" })).toBeEnabled();
  await expect(page.getByRole("heading", { name: "Delete 30 files" })).toBeInViewport();
  await fits(page);
  const jump = page.getByRole("button", { name: "Review 1 other change" });
  await expect(jump).toBeInViewport();
  await jump.press("Enter");
  await expect(page.getByRole("heading", { name: "It also makes these changes" })).toBeFocused();
  await expect(page.getByRole("region", { name: "New plan.txt" })).toBeInViewport();
  expect(await drive.read("old/0.txt")).toBe("x");
  expect(await drive.paths()).not.toContain("plan.txt");
});

async function holdDelete(client, files, path, message) {
  const drive = await client.drive(files);
  const agent = await proofreader(client, drive);
  const { rev } = await client.send("GET", `${drive.base}/rules`);
  await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "own", name: "Protect field notes", where: ["**"], effect: "hold" }] });
  await expect(agent.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), message, ops: [{ kind: "delete", path, base: (await client.send("GET", drive.base)).seq }],
  })).rejects.toThrow(/held/);
  return drive;
}

test("a rule cannot bury a deletion below a long message in a short window", async ({ page, client, signIn }) => {
  const drive = await holdDelete(client, { "retired.txt": "Old plan" }, "retired.txt", "Field notes. ".repeat(70));
  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  await page.goto(drive.url("", "needs"));
  await page.getByRole("row").filter({ hasText: "retired.txt" }).click();
  await expect(page.getByRole("button", { name: "Allow" })).toBeEnabled();
  await expect(page.getByRole("heading", { name: "Delete retired.txt" })).toBeInViewport();
  await expect(page.getByText("1 deletion", { exact: true })).toBeInViewport();
  await expect(page.getByText(/Protect field notes/)).toBeVisible();
  await fits(page);
  await page.getByRole("button", { name: "Refuse" }).click();
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  expect(await drive.read("retired.txt")).toBe("Old plan");
});

test("a rule held on one folder shows the number of files that would go", async ({ page, client, signIn }) => {
  const drive = await holdDelete(client, { "old/one.txt": "one", "old/two.txt": "two", "old/three.txt": "three" }, "old");
  const { holds: [hold] } = await client.send("GET", `${drive.base}/holds`);
  const { would } = await client.send("GET", `${drive.base}/holds/${hold.id}`);
  expect(would.files).toBe(3);
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByRole("button", { name: "Allow" })).toBeEnabled();
  await expect(page.getByText("3 deletions", { exact: true })).toBeInViewport();
  await expect(page.getByRole("region", { name: "Deleted old" })).toBeVisible();
  expect(await drive.read("old/one.txt")).toBe("one");
});
