import { dialog, drivesNav, expect, link, test } from "./helpers.js";

// Only this seed uses a loopback HTTPS server with a test certificate.
test.use({ seed: "setup", ignoreHTTPSErrors: true });

test("claim the drive once and hand a file between two agents", async ({ page, server, request, problems }) => {
  problems.allow(/status of 401 .*\/v1\/(me|drives|setup)$/);
  const code = page.getByLabel("Setup code", { exact: true });
  const claim = page.getByRole("button", { name: "Claim drive" });
  await page.goto(server.url);
  await expect(code).toHaveAttribute("type", "password");
  await code.fill("wrong code");
  await claim.click();
  await expect(page.getByRole("alert")).toContainText(/setup code did not match/i);
  await expect(code).toBeFocused();
  await expect(drivesNav(page)).toHaveCount(0);

  await code.fill(server.setup_code);
  await claim.click();
  await expect(page).toHaveURL(`${server.url}/files/${server.drive}`);
  await expect(drivesNav(page)).toBeVisible();
  expect(await page.evaluate((secret) => JSON.stringify([localStorage, sessionStorage, history.state]).includes(secret),
    server.setup_code)).toBe(false);
  const cookie = (await page.context().cookies()).find((item) => item.name === "bonito_session");
  expect(cookie).toMatchObject({ httpOnly: true, secure: true, sameSite: "Strict" });

  const connect = async () => {
    await page.getByRole("button", { name: "Connect an agent" }).click();
    const box = dialog(page);
    await box.getByRole("combobox", { name: "Agent" }).selectOption({ label: "A sandbox or script" });
    await box.getByRole("button", { name: "Continue" }).click();
    const command = await box.getByRole("group", { name: "Command" }).innerText();
    const token = command.match(/bon_[\w-]+/)[0];
    expect(command.includes(server.url)).toBe(true);
    await box.getByText("Try a first edit").click();
    await expect(box.getByRole("group", { name: "First write" })).toContainText("launch-test.md");
    await expect(box.getByRole("group", { name: "Handoff prompt" })).toContainText("plan.md");
    await box.getByRole("button", { name: "Done" }).click();
    return { Authorization: `Bearer ${token}` };
  };
  const first = await connect();
  const second = await connect();
  expect(first.Authorization === second.Authorization).toBe(false);

  // The workers use distinct credentials without the owner's cookie.
  const files = `${server.url}/v1/drives/${server.drive}/files`;
  const write = await request.put(`${files}/launch-test.md?base=0`, { headers: first, data: "Launch on Friday\n" });
  await expect(write).toBeOK();
  await expect(link(page, "launch-test.md")).toBeVisible();
  const brief = await request.get(`${files}/launch-test.md`, { headers: second });
  await expect(brief).toBeOK();
  const date = await brief.text();
  expect(date).toBe("Launch on Friday\n");
  const plan = await request.put(`${files}/plan.md?base=0`, { headers: second, data: "- [ ] " + date });
  await expect(plan).toBeOK();
  await expect(link(page, "plan.md")).toBeVisible();
  await page.reload();
  await expect(link(page, "launch-test.md")).toBeVisible();
  await expect(link(page, "plan.md")).toBeVisible();

  await page.getByRole("button", { name: /^You are/ }).click();
  await page.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(page).toHaveURL(server.url + "/");
  await expect(drivesNav(page)).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("heading", { name: "Sign in to Bonito Drive" })).toBeVisible();
  await expect(code).toHaveCount(0);
  await page.getByText("Lost access to your server?").click();
  await expect(page.getByText("./bin/bonito open --print", { exact: true })).toBeVisible();
  expect(await (await request.get(server.url + "/v1/setup")).json()).toEqual({ available: false });
});
