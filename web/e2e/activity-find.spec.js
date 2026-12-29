import { Client, dialog, expect, test } from "./helpers.js";

const filter = (page) => page.getByRole("searchbox", { name: "Filter by path" });
const rows = (page) => page.getByRole("grid", { name: "Activity" }).getByRole("row");

for (const width of [1280, 640]) {
  test(`find a renamed file by any name and review the whole session at ${width}px`, async ({ client, page, signIn, problems }, info) => {
    const drive = await client.drive({ "Team/outline.md": "A first version" });
    const label = "Editorial assistant for the annual report";
    const { secret } = await client.send("POST", "/v1/tokens", { label, kind: "agent", grants: [{ drive: drive.id, write: true }] });
    const agent = new Client({ url: client.url, token: secret });
    const session = { "Bonito-Session": "revision" };
    await agent.send("PUT", `${drive.base}/files/Team/notes.md?base=0`, "For review", session);
    const { rev } = await drive.stat("Team/notes.md");
    for (const [from, to] of [["outline.md", "draft.md"], ["draft.md", "final.md"]]) {
      const file = await drive.stat(`Team/${from}`);
      const ops = [{ kind: "move", id: file.id, base: file.rev, to: `Team/${to}` }];
      await agent.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops }, session);
    }
    await agent.send("PUT", `${drive.base}/files/Team/other.md?base=0`, "Separate work", { "Bonito-Session": "other" });

    await page.setViewportSize({ width, height: 844 });
    await signIn();
    await page.goto(drive.url("Team", "activity"));
    const who = page.getByRole("combobox", { name: "Show changes by" });
    const original = rows(page).filter({ hasText: "Added outline.md" });
    const other = rows(page).filter({ hasText: "other.md" });
    await expect(other).toBeVisible();
    await filter(page).fill("TEAM/OutLiNe");
    await expect(original).toBeVisible();
    await expect(other).toHaveCount(0);
    await who.selectOption({ label: `${label} (for you)` });
    await expect(original).toHaveCount(0);
    const change = rows(page).filter({ hasText: label });
    await expect(change).toHaveCount(1);
    await filter(page).press("Escape");
    await expect(filter(page)).toHaveValue("");
    await expect(other).toBeVisible();
    await expect(original).toHaveCount(0);
    const beforeTyping = await page.evaluate(() => history.length);
    await filter(page).pressSequentially("draft.md");
    await expect(filter(page)).toHaveValue("draft.md");
    await expect(change).toHaveCount(1);
    expect(await page.evaluate(() => history.length)).toBe(beforeTyping);

    const list = page.locator(".split-list");
    for (const size of width === 1280 ? [width, 240] : [width]) {
      if (size === 240) {
        await page.getByRole("separator", { name: "Width of the list" }).dragTo(page.getByRole("main"), { targetPosition: { x: 40, y: 80 } });
        await expect(list).toHaveCSS("width", "240px");
      }
      await expect(change).toContainText("draft.md");
      for (const colorScheme of ["light", "dark"]) {
        await page.emulateMedia({ colorScheme });
        const pane = await list.boundingBox();
        for (const control of [who, filter(page)]) {
          await expect(control).toBeInViewport({ ratio: 1 });
          const box = await control.boundingBox();
          expect(box.x).toBeGreaterThanOrEqual(pane.x);
          expect(box.x + box.width).toBeLessThanOrEqual(pane.x + pane.width);
        }
        if (process.env.SHOTS) {
          if (info.project.name === "webkit") problems.allow(/web-inspector:|Refused to apply a stylesheet/);
          await page.screenshot({ path: `${process.env.SHOTS}/activity-find-${info.project.name}-${size}-${colorScheme}.png` });
        }
      }
    }

    await change.click();
    await expect(page).toHaveURL((url) => url.searchParams.get("item") === `group/${rev}` && [...url.searchParams.values()].includes("draft.md"));
    const files = page.getByRole("main").getByRole("link", { name: /^(final|notes)\.md$/ });
    await expect(files).toHaveText(["final.md", "notes.md"]);
    await page.getByRole("button", { name: /^Undo what/ }).click();
    await expect(dialog(page).getByRole("list", { name: "Will be put back" })).toContainText("Team/outline.md");
    await expect(dialog(page).getByRole("list", { name: "Will go to the trash" })).toContainText("Team/notes.md");
    await expect(dialog(page)).not.toContainText("other.md");
    await dialog(page).getByRole("button", { name: "Cancel" }).click();
    await page.reload();
    await expect(page.getByRole("heading", { name: label })).toBeVisible();
    await expect(files).toHaveText(["final.md", "notes.md"]);
    await expect(filter(page)).toHaveValue("draft.md");
    await expect(change).toContainText("draft.md");
  });
}

test("show older changes when just one loaded change matches", async ({ client, page, signIn }) => {
  const drive = await client.drive({ "budget-old.md": "Earlier" });
  const ops = Array.from({ length: 201 }, (_, i) => ({ kind: "mkdir", path: `batch-${i}` }));
  await client.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops }, { "Bonito-Session": "batch" });
  await drive.write("budget-new.md", "Latest");
  await signIn();

  // Type while history is arriving, before the short unfiltered list can request the next page.
  const held = Promise.withResolvers();
  await page.route(`**${drive.base}/history?*`, async (route) => { await held.promise; await route.continue(); }, { times: 1 });
  try {
    await page.goto(drive.url("", "activity"));
    await filter(page).fill("BUDGET");
  } finally {
    held.resolve();
  }
  const recent = rows(page).filter({ hasText: "budget-new.md" });
  const old = rows(page).filter({ hasText: "budget-old.md" });
  const older = page.getByRole("button", { name: "Show older" });
  await expect(recent).toBeVisible();
  await expect(older).toBeVisible();
  await filter(page).fill("budget-old.md");
  await expect(page.getByText(/loaded changes/i)).toBeVisible();
  await expect(page.getByRole("button", { name: /^Undo/ })).toHaveCount(0);
  await expect(older).toBeVisible();
  await filter(page).fill("BUDGET");
  await expect(recent).toBeVisible();
  await expect(old).toHaveCount(0);
  await older.click();
  await expect(old).toBeVisible();
  await expect(filter(page)).toHaveValue("BUDGET");
  await expect(rows(page).filter({ hasText: "201 folders" })).toHaveCount(0);
  await filter(page).press("ArrowDown");
  await expect(page.getByRole("grid", { name: "Activity" })).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(old).toHaveAttribute("aria-selected", "true");
  await expect(page.locator(".split-detail")).toContainText("budget-old.md");
});

test("a matching old folder stays visible when a file keeps its name", async ({ client, page, signIn }) => {
  const drive = await client.drive({ "East/bid.md": "Bid", "West/": "" });
  const { id, rev } = await drive.stat("East/bid.md");
  const { seq } = await client.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), ops: [{ kind: "move", id, base: rev, to: "West/bid.md" }],
  }, { "Bonito-Session": "move" });
  await signIn();
  const selected = `${drive.url("", "activity")}?item=group%2F${seq}`;
  await page.goto(`${selected}&filter=east%2Fbid`);
  await expect(rows(page).filter({ hasText: "Moved" })).toContainText("East/bid.md");
  await page.goto(`${selected}&filter=missing`);
  await expect(page.locator(".split-detail")).toContainText("This change is unavailable");
  await expect(page.getByRole("button", { name: /^Undo/ })).toHaveCount(0);
});
