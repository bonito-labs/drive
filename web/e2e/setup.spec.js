import { dialog, drivesNav, expect, link, test } from "./helpers.js";

// Only this seed uses a loopback HTTPS server with a test certificate.
test.use({ seed: "setup", ignoreHTTPSErrors: true });

test("claim the drive once and hand a file between two agents", async ({ page, browser, server, request, problems }) => {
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
  await expect(page.getByRole("heading", { name: /Meet Bonito Drive/ })).toBeVisible();
  await expect(drivesNav(page)).toHaveCount(0);
  expect(await page.evaluate((secret) => JSON.stringify([localStorage, sessionStorage, history.state]).includes(secret),
    server.setup_code)).toBe(false);
  const cookie = (await page.context().cookies()).find((item) => item.name === "bonito_session");
  expect(cookie).toMatchObject({ httpOnly: true, secure: true, sameSite: "Strict" });

  const connect = async (firstRun = false) => {
    if (firstRun) {
      await page.getByRole("button", { name: "Next" }).click();
      await page.getByRole("button", { name: "Next" }).click();
      await page.getByRole("button", { name: "More agents" }).click();
      await page.getByRole("menuitem", { name: "A sandbox or script" }).click();
    } else {
      await page.getByRole("button", { name: "Connect an agent" }).click();
    }
    const box = dialog(page);
    const agent = box.getByRole("combobox", { name: "Agent" });
    if (firstRun) await expect(agent).toHaveValue("sandbox");
    else await agent.selectOption({ label: "A sandbox or script" });
    await box.getByRole("button", { name: "Continue" }).click();
    const command = await box.getByRole("group", { name: "Command" }).innerText();
    const token = command.match(/bon_[\w-]+/)[0];
    expect(command.includes(server.url)).toBe(true);
    await box.getByText("Try a first edit").click();
    const sample = box.getByRole("group", { name: "First write" });
    await expect(sample).toContainText("launch-test.md");
    await expect(sample).toContainText("Check links");
    await expect(box.getByRole("group", { name: "Handoff prompt" })).toContainText("plan.md");
    await box.getByRole("button", { name: "Done" }).click();
    return { Authorization: `Bearer ${token}` };
  };
  const first = await connect(true);
  await expect(drivesNav(page)).toBeVisible();
  await expect(page.getByText(/Before signing out/)).toBeVisible();
  const second = await connect();
  expect(first.Authorization === second.Authorization).toBe(false);

  // The workers use distinct credentials without the owner's cookie.
  const files = `${server.url}/v1/drives/${server.drive}/files`;
  const briefText = "Launch on Friday\nCheck links\nPublish notes\nNotify users\n";
  const write = await request.put(`${files}/launch-test.md?base=0`, { headers: first, data: briefText });
  await expect(write).toBeOK();
  await expect(link(page, "launch-test.md")).toBeVisible();
  const brief = await request.get(`${files}/launch-test.md`, { headers: second });
  await expect(brief).toBeOK();
  const content = await brief.text();
  expect(content).toBe(briefText);
  const [date, ...tasks] = content.trimEnd().split("\n");
  const checklist = [date, ...tasks.map((task) => "- [ ] " + task)].join("\n");
  const plan = await request.put(`${files}/plan.md?base=0`, { headers: second, data: checklist });
  await expect(plan).toBeOK();
  await expect(link(page, "plan.md")).toBeVisible();
  await page.reload();
  await expect(link(page, "launch-test.md")).toBeVisible();
  await expect(link(page, "plan.md")).toBeVisible();

  await drivesNav(page).getByRole("link", { name: "Agents and devices" }).click();
  const here = page.getByRole("button", { name: "Sign out here" });
  await here.click();
  await expect(dialog(page)).toContainText("Sign in another browser or run bonito login first");
  await dialog(page).getByRole("button", { name: "Cancel" }).click();
  await page.getByRole("button", { name: "Sign in another browser" }).click();
  const url = await dialog(page).getByRole("group", { name: "Sign-in link" }).innerText();
  const backup = await browser.newContext({ ignoreHTTPSErrors: true });
  try {
    const other = await backup.newPage();
    await other.goto(url);
    await expect(drivesNav(other)).toBeVisible();
    await dialog(page).getByRole("button", { name: "Done" }).click();
    await expect.poll(() => page.evaluate(() => sessionStorage.getItem("bonito.claimed"))).toBeNull();
    await page.getByRole("button", { name: "Close Settings" }).click();
    await page.getByRole("button", { name: /^You are/ }).click();
    await page.getByRole("menuitem", { name: "Sign out" }).click();
    await expect(drivesNav(page)).toHaveCount(0);
    await other.reload();
    await link(other, "plan.md").click();
    await expect(other.getByRole("main")).toContainText("Notify users");
  } finally {
    await backup.close();
  }
  await expect(page).toHaveURL(server.url + "/");
  await expect(drivesNav(page)).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("heading", { name: "Sign in to Bonito Drive" })).toBeVisible();
  await expect(code).toHaveCount(0);
  await page.getByText("Lost access to your server?").click();
  await expect(page.getByText("./bin/bonito open --print", { exact: true })).toBeVisible();
  expect(await (await request.get(server.url + "/v1/setup")).json()).toEqual({ available: false });
});
