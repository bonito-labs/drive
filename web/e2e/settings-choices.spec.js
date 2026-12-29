import { dialog, expect, link, test } from "./helpers.js";

test.use({ seed: "empty", screenshot: "off", trace: "off" });

test("drive choices keep one right edge and lead to settings over the same workspace", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "Orders.txt": "Print 400" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "Orders.txt")).toBeVisible();
  const url = page.url();
  await page.keyboard.press("Control+,");
  const nav = page.getByRole("navigation", { name: "Settings" });
  const panel = page.getByRole("dialog", { name: "Settings", exact: true }).getByRole("main");
  for (const width of [1152, 640]) {
    await page.setViewportSize({ width, height: 560 });
    await nav.getByRole("link", { name: "Preferences", exact: true }).click();
    const selected = await panel.getByRole("combobox", { name: "Drive", exact: true }).boundingBox();
    await nav.getByRole("link", { name: "My drives", exact: true }).click();
    const startup = await panel.getByRole("combobox", { name: "Open at startup" }).boundingBox();
    expect(startup.width).toBeCloseTo(selected.width, 0);
    expect(startup.x).toBeCloseTo(selected.x, 0);
    await panel.getByRole("link", { name: drive.name }).click();
    await expect(panel.getByRole("heading", { name: drive.name })).toBeVisible();
    const ends = await panel.locator("button.drive-option > .icon:last-child").evaluateAll((icons) =>
      icons.map((icon) => icon.getBoundingClientRect().right));
    expect(ends).toHaveLength(3);
    for (const end of ends) expect(end).toBeCloseTo(selected.x + selected.width, 0);
    await expect(page).toHaveURL(url);
  }
});

test("folder, access, lifetime and agent stay locked together while the grant is pending", async ({ page, signIn, client, problems }) => {
  const folder = "Project " + "Archive".repeat(16);
  const drive = await client.drive({ [folder + "/"]: "" });
  const entry = await drive.stat(folder);
  await signIn();
  await page.setViewportSize({ width: 640, height: 400 });
  await page.goto(drive.url("", "access"));
  await page.getByRole("button", { name: "Connect an agent" }).click();
  const box = dialog(page);
  const select = (name) => box.getByRole("combobox", { name, exact: true });
  await select("Agent").selectOption("sandbox");
  await select("Works for").selectOption({ label: "1 hour" });
  await select("Permission").selectOption("read");
  await select("Access to").selectOption("folder");
  await box.last().getByRole("button", { name: folder }).click();
  await box.last().getByRole("button", { name: "Use this folder" }).click();
  await expect(box.locator(".agent-folder")).toContainText("Only " + folder);
  await expect(box.getByRole("radio")).toHaveCount(0);
  expect(await box.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);

  const sent = Promise.withResolvers();
  problems.allow(/status of 500 .*\/v1\/tokens$/);
  await page.route("**/v1/tokens", (route) => route.request().method() === "POST" ? sent.resolve(route) : route.continue());
  await box.getByRole("button", { name: "Continue" }).click();
  const request = await sent.promise;
  const change = box.getByRole("button", { name: "Change folder" });
  try {
    expect(request.request().postDataJSON()).toMatchObject({
      kind: "sandbox", ttl: 3600e9,
      grants: [{ drive: drive.id, folder, folder_id: entry.id, write: false }],
    });
    for (const name of ["Agent", "Access to", "Permission", "Works for"]) await expect(select(name)).toBeDisabled();
    await expect(change).toBeDisabled();
  } finally {
    await request.fulfill({ status: 500, json: { error: { code: "internal", message: "Try again." } } });
  }
  await expect(change).toBeEnabled();
  await expect(select("Permission")).toHaveValue("read");
  await expect(select("Access to")).toHaveValue("folder");
  await expect(box.locator(".agent-folder")).toContainText("Only " + folder);
  await expect(box.getByRole("alert")).toHaveText("Try again.");
});
