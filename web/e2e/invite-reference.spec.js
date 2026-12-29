import { dialog, expect, link, test, toast } from "./helpers.js";

test.use({ seed: "empty", viewport: { width: 640, height: 568 } });

test("two editor invites can be told apart when made, revisited and cancelled", async ({ page, signIn, client, browser, problems }) => {
  const drive = await client.drive({ "a.txt": "a" });
  await signIn();
  await page.goto(drive.url("", "people"));
  const open = page.getByRole("list", { name: "Open invites" });
  const make = async () => {
    await page.getByRole("button", { name: "Invite someone" }).click();
    const box = dialog(page);
    await box.getByRole("button", { name: "Make link" }).click();
    const url = await box.getByRole("group", { name: "Invite link" }).innerText();
    const reference = await box.getByText(/Listed as .* in Open invites/).locator("code").innerText();
    await expect(box.getByRole("button", { name: "Done" })).toBeInViewport({ ratio: 1 });
    await box.getByRole("button", { name: "Done" }).click();
    await expect(open.getByText(reference, { exact: true })).toBeVisible();
    return { reference, url };
  };
  const first = await make();
  const second = await make();
  expect(first.reference).not.toBe(second.reference);
  await page.reload();
  const rows = open.getByRole("listitem");
  await expect(rows).toHaveCount(2);
  const active = async () => (await client.send("GET", drive.base + "/invites")).invites;
  const ids = (await active()).map(({ id }) => id);
  expect(await page.evaluate(() => document.body.innerHTML.includes("/join#"))).toBe(false);
  for (const { reference } of [first, second]) {
    const row = rows.filter({ hasText: reference });
    await expect(row).toContainText("Editor invite");
    await expect(row).toContainText("7 days left");
    await expect(row.getByRole("button", { name: new RegExp(reference) })).toBeInViewport({ ratio: 1 });
  }
  await page.setViewportSize({ width: 800, height: 568 });
  expect(await open.getByText(first.reference).evaluate((el) => el.getClientRects().length)).toBe(1);
  await open.getByRole("button", { name: new RegExp(first.reference) }).press("Enter");
  await expect(toast(page, first.reference)).toBeVisible();
  await expect(rows).toHaveCount(1);
  await expect(rows).toContainText(second.reference);
  expect((await active()).map(({ id }) => id)).toEqual([ids[1]]);

  const guest = await browser.newPage();
  guest.on("pageerror", (error) => problems.seen.push(error.message));
  await guest.goto(first.url);
  await expect(guest.getByRole("heading", { name: "This invite does not work" })).toBeVisible();
  await guest.goto(second.url);
  await guest.getByLabel("Your name").fill("Rhea Lane");
  await guest.getByRole("button", { name: "Join", exact: true }).click();
  await expect(link(guest, "a.txt")).toBeVisible();
  await guest.close();
  expect(await active()).toHaveLength(0);
  await page.reload();
  await expect(page.getByRole("button", { name: /^Role of Rhea Lane: Editor/ })).toBeVisible();
  await expect(open).toHaveCount(0);
});

test("similar invite IDs keep distinct cancellation labels", async ({ page, signIn, client }) => {
  const drive = await client.drive();
  await signIn();
  const invites = ["inv_abcdefghabcdefgh", "inv_abcdefghijklmnop"].map((id) => ({
    id, drive: drive.id, role: "editor", expires: new Date(Date.now() + 86400000).toISOString(),
  }));
  await page.route("**" + drive.base + "/invites", (route) => route.fulfill({ json: { invites } }));
  await page.goto(drive.url("", "people"));
  const open = page.getByRole("list", { name: "Open invites" });
  const buttons = open.getByRole("button", { name: /Cancel the editor invite/ });
  await expect(buttons).toHaveCount(2);
  const labels = await buttons.evaluateAll((items) => items.map((b) => b.getAttribute("aria-label")));
  expect(new Set(labels).size).toBe(2);
  for (const button of await buttons.all()) await expect(button).toBeInViewport({ ratio: 1 });
});
