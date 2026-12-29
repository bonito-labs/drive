import { expect, forgive, test } from "./helpers.js";

test.use({ seed: "empty" });

test("browser sign-in starts with the link and still offers the terminal and token", async ({ page, server, problems }) => {
  await page.goto(server.url);
  await expect(page.getByRole("heading", { name: "Sign in to Bonito Drive" })).toBeVisible();
  await expect(page.getByRole("paragraph").first()).toContainText(/Agents and devices.*Sign in another browser/);
  await expect(page.getByText("bonito open", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Use a token instead" }).press("Enter");
  await expect(page.getByLabel("Token", { exact: true })).toBeFocused();
  forgive(problems);
});

for (const [role, permission, width] of [["viewer", "You can read files.", 640], ["editor", "You can change files.", 1100]]) {
  test(`a new ${role} sees their access before joining, with the terminal command on request`, async ({ page, client, problems }) => {
    const drive = await client.drive();
    const { url } = await client.send("POST", `${drive.base}/invites`, { role });
    await page.setViewportSize({ width, height: 650 });
    await page.goto(url);
    await expect(page.getByRole("heading", { name: `Ana Ruiz invites you to ${drive.name}` })).toBeVisible();
    await expect(page.getByText(permission)).toBeInViewport({ ratio: 1 });
    const name = page.getByLabel("Your name");
    const person = role === "viewer" ? "Reed Parker" : "Lin Koh";
    const join = page.getByRole("button", { name: "Join", exact: true });
    const command = page.getByRole("group", { name: "Terminal command" });
    const toggle = page.getByText("Join from a terminal", { exact: true });
    await expect(join).toBeInViewport({ ratio: 1 });
    await expect(command).toBeHidden();
    await name.fill(person);
    await toggle.press("Enter");
    await expect(command).toBeVisible();
    expect(await command.evaluate((el) => el.textContent.startsWith("bonito join ") && el.textContent.includes(location.href))).toBe(true);
    await expect(page.getByRole("button", { name: "Copy the terminal command" })).toBeInViewport({ ratio: 1 });
    await toggle.press("Space");
    await expect(command).toBeHidden();
    await expect(name).toHaveValue(person);
    await join.click();
    await expect(page).toHaveURL(drive.url());
    forgive(problems);
  });
}

test("pairing fits a narrow window and shows both decisions with the access warning", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 600 });
  await signIn();
  await page.goto(client.url + "/device");
  const input = page.getByLabel("The code its terminal shows");
  await expect(input).toHaveValue("");
  expect(await page.getByRole("main").evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
  // A worker can outlive the ten-minute code created when its server started.
  const device = await client.send("POST", "/v1/device", { label: "bonito on studio" }, { Authorization: "" });
  await input.fill(device.user_code);
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page.getByText("bonito on studio")).toBeVisible();
  await expect(page.getByText(/can do everything you can/)).toBeInViewport({ ratio: 1 });
  for (const name of ["Let it in", "Refuse"]) await expect(page.getByRole("button", { name })).toBeInViewport({ ratio: 1 });
});
