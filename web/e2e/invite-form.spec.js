import { dialog, expect, test } from "./helpers.js";

test.use({ seed: "empty", viewport: { width: 640, height: 568 } });

test("the invite shows its access, expiry and actions together in a short window", async ({ page, signIn, client }) => {
  const drive = await client.drive();
  await signIn();
  await page.goto(drive.url("", "people"));
  await page.getByRole("button", { name: "Invite someone" }).click();
  const box = dialog(page);
  await expect(box.getByRole("button", { name: "Let others in…" })).toBeVisible();
  const role = box.getByRole("combobox", { name: "Role" });
  const days = box.getByRole("combobox", { name: "Link expires in" });
  await expect(role).toHaveValue("editor");
  await expect(days).toHaveValue("7");
  for (const value of ["viewer", "editor", "owner"]) {
    await role.selectOption(value);
    await expect(box.getByText(/delete this drive/)).toHaveCount(value === "owner" ? 1 : 0);
    await expect(box.getByRole("button", { name: "Make link" })).toBeInViewport({ ratio: 1 });
    expect(await box.evaluate((node) => node.scrollWidth <= node.clientWidth && node.scrollHeight <= node.clientHeight)).toBe(true);
  }
  await box.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByRole("list", { name: "Open invites" })).toHaveCount(0);
});

test("the role and duration stay with the link while it is being made", async ({ page, signIn, client }) => {
  const drive = await client.drive();
  await signIn();
  await page.goto(drive.url("", "people"));
  await page.getByRole("button", { name: "Invite someone" }).click();
  const box = dialog(page);
  const share = box.getByRole("button", { name: "Let others in…" });
  await expect(share).toBeVisible();
  const role = box.getByRole("combobox", { name: "Role" });
  const days = box.getByRole("combobox", { name: "Link expires in" });
  await role.selectOption("viewer");
  await days.selectOption("1");
  const sent = Promise.withResolvers();
  await page.route("**" + drive.base + "/invites", (route) =>
    route.request().method() === "POST" ? sent.resolve(route) : route.continue());
  await box.getByRole("button", { name: "Make link" }).click();
  const route = await sent.promise;
  try {
    expect(route.request().postDataJSON()).toMatchObject({ role: "viewer", ttl: 86_400e9 });
    for (const control of [role, days, share]) await expect(control).toBeDisabled();
  } finally {
    await route.continue();
  }
  await expect(box.getByRole("group", { name: "Invite link" })).toBeVisible();
  await expect(box).toContainText("One person can join as a viewer within 1 day. Copy the link now. It won’t appear again.");
  const outer = await box.locator(".paste").first().boundingBox(), copy = await box.getByRole("button", { name: "Copy the invite link" }).boundingBox();
  expect(copy.x + copy.width).toBeLessThan(outer.x + outer.width);
  await expect(box).toContainText("only works on this computer");
  await box.getByRole("button", { name: "Done" }).click();
  await expect(page.getByRole("list", { name: "Open invites" })).toContainText("Viewer invite");
});
