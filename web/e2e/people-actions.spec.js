import { Client, dialog, expect, forgive, test } from "./helpers.js";

// Other suites add agents to the shared server, pushing Devices below the fold.
test.use({
  seed: "empty",
  client: async ({ viewerServer }, use) => use(new Client(viewerServer)),
});

test("drive actions are separate from invitations and still require confirmation", async ({ page, signIn, client }) => {
  const drive = await client.drive();
  await signIn();
  await page.goto(drive.url("", "people"));
  const actions = page.getByRole("button", { name: "Drive actions" });
  await expect(page.getByRole("button", { name: "Invite someone" })).toBeVisible();
  await expect(page.getByRole("button", { name: /Delete drive/ })).toHaveCount(0);
  await actions.press("Enter");
  await page.getByRole("menuitem", { name: "Rename drive…" }).press("Enter");
  await expect(dialog(page).getByRole("textbox")).toHaveValue(drive.name);
  await page.keyboard.press("Escape");
  await actions.click();
  await page.getByRole("menuitem", { name: "Delete drive…" }).click();
  await expect(dialog(page)).toContainText("You cannot undo this.");
  await dialog(page).getByRole("button", { name: "Delete drive" }).click();
  await expect(dialog(page).getByRole("alert")).toContainText("not the drive's name");
  await dialog(page).getByRole("button", { name: "Cancel" }).click();
  await expect(actions).toBeVisible();
});

test("an invite stays visible and cancellable in a narrow window, with a separate terminal command", async ({ page, signIn, client }) => {
  const drive = await client.drive();
  await page.setViewportSize({ width: 640, height: 740 });
  await signIn();
  await page.goto(drive.url("", "people"));
  await page.getByRole("button", { name: "Invite someone" }).click();
  await dialog(page).getByRole("button", { name: "Make link" }).click();
  await expect(dialog(page).getByRole("group", { name: "Invite link" })).toBeVisible();
  const terminal = dialog(page).getByRole("group", { name: "Terminal command" });
  await expect(terminal).toBeHidden();
  await dialog(page).getByText("Join from a terminal").press("Enter");
  await expect(terminal).toBeVisible();
  await dialog(page).getByRole("button", { name: "Done" }).click();
  const open = page.getByRole("list", { name: "Open invites" });
  await expect(open).toContainText("Editor invite");
  await expect(open).toContainText("7 days left");
  const cancel = open.getByRole("button", { name: /Cancel the editor invite/ });
  await expect(cancel).toBeInViewport({ ratio: 1 });
  await cancel.click();
  await expect(open).toHaveCount(0);
});

test("a viewer can leave but cannot open drive actions", async ({ page, client, problems }) => {
  const drive = await client.drive();
  const { url } = await client.send("POST", drive.base + "/invites", { role: "viewer" });
  await page.goto(url);
  await page.getByLabel("Your name").fill("Sam Reed");
  await page.getByRole("button", { name: "Join", exact: true }).click();
  await page.getByRole("link", { name: "People", exact: true }).click();
  await expect(page.getByRole("button", { name: "Leave this drive" })).toBeVisible();
  await expect(page.getByRole("button", { name: /Drive actions|Invite someone/ })).toHaveCount(0);
  forgive(problems);
});

test("the current browser stays identifiable beside the sign-out action", async ({ page, client, signIn, problems }) => {
  await client.drive();
  await client.send("POST", "/v1/tokens", { label: "Study laptop", kind: "device" });
  await signIn();
  await page.getByRole("link", { name: "Agents and devices" }).click();
  const devices = page.getByRole("list", { name: "Devices" });
  const current = devices.getByRole("listitem").first();
  const signOut = current.getByRole("button", { name: "Sign out here" });
  await expect(current).toContainText("(this browser)");
  await expect(devices.getByRole("button", { name: "Sign out here" })).toHaveCount(1);
  await expect(signOut).toHaveText("Sign out");
  for (const width of [1140, 840, 721, 720, 719, 640]) {
    await page.setViewportSize({ width, height: 760 });
    await expect(current.getByText("(this browser)")).toBeInViewport({ ratio: 1 });
    await expect(signOut).toBeInViewport({ ratio: 1 });
    expect(await current.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  }
  await signOut.click();
  await expect(dialog(page)).toHaveAccessibleName("Sign out of this browser?");
  await expect(dialog(page)).toContainText("This signs you out of this browser.");
  await expect(dialog(page)).toContainText("Agents you connected from it keep working.");
  await expect(dialog(page)).toContainText("To get back in you need a new sign-in link.");
  await dialog(page).getByRole("button", { name: "Cancel" }).click();
  await expect(dialog(page)).toHaveCount(0);
  await page.reload();
  await signOut.click();
  await dialog(page).getByRole("button", { name: "Sign out" }).click();
  await expect(page.getByRole("heading", { name: "Sign in to Bonito Drive" })).toBeVisible();
  forgive(problems);
});
