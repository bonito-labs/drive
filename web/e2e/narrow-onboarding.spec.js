import { Drive, dialog, expect, forgive, test } from "./helpers.js";

test.use({ seed: "empty", viewport: { width: 640, height: 568 } });

const invite = async (client, drive) => (await client.send("POST", `${drive.base}/invites`, { role: "viewer" })).url;

async function join(page, client, name) {
  const drive = await client.drive();
  await page.goto(await invite(client, drive));
  await page.getByLabel("Your name").fill(name);
  await page.getByRole("button", { name: "Join", exact: true }).click();
  await expect(page).toHaveURL(drive.url());
  return drive;
}

test("an invite with long names fits a narrow screen", async ({ page, client, problems }) => {
  const person = "W".repeat(80);
  await join(page, client, person);
  const { id, name } = await client.send("POST", "/v1/drives", { name: "M".repeat(90) });
  await page.goto(await invite(client, new Drive(client, id, name)));
  const title = page.getByRole("heading", { name: `Ana Ruiz invites you to ${name}` });
  const button = page.getByRole("button", { name: `Join as ${person}` });
  await expect(button).toBeVisible();
  const main = page.getByRole("main");
  expect(await main.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
  for (const part of [title, button]) {
    const box = await part.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(640);
  }
  await button.click();
  await expect(page).toHaveURL(`${client.url}/files/${id}`);
  forgive(problems);
});

test("a refused token puts the keyboard back in its field with the reason", async ({ page, server, problems }) => {
  problems.allow(/status of 40\d .*\/v1\/session$/);
  await page.goto(server.url);
  await page.getByRole("button", { name: "Use a token instead" }).click();
  const token = page.getByLabel("Token", { exact: true });
  const submit = page.getByRole("button", { name: "Sign in", exact: true });
  await expect(token).toBeFocused();
  await submit.click();
  await expect(token).toBeFocused();
  await expect(token).toHaveAccessibleDescription("Paste a token first.");
  await token.fill("not a token");
  await expect(token).toHaveAccessibleDescription("");
  await submit.click();
  const alert = page.getByRole("alert");
  await expect(alert).toBeVisible();
  await expect(token).toBeFocused();
  await expect(token).toHaveValue("not a token");
  await expect(token).toHaveAccessibleDescription(await alert.textContent());
  forgive(problems);
});

test("a failed join keeps the name and the keyboard where it can be tried again", async ({ page, client, problems }) => {
  problems.allow(/status of 503 .*\/v1\/join$/);
  const drive = await client.drive();
  await page.goto(await invite(client, drive));
  const name = page.getByLabel("Your name");
  const button = page.getByRole("button", { name: "Join", exact: true });
  await button.click();
  await expect(name).toBeFocused();
  await expect(name).toHaveAccessibleDescription("Enter your name first.");
  await page.route("**/v1/join", (route) => route.fulfill({ status: 503 }), { times: 1 });
  await name.fill("Noor Haddad");
  await button.click();
  await expect(page.getByRole("alert")).toBeVisible();
  await expect(name).toBeFocused();
  await expect(name).toHaveValue("Noor Haddad");
  await expect(name).toHaveAccessibleDescription(/server is busy/);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(drive.url());

  const second = await client.drive();
  await page.goto(await invite(client, second));
  await page.route("**/v1/join", (route) => route.fulfill({ status: 503 }), { times: 1 });
  const joinAs = page.getByRole("button", { name: "Join as Noor Haddad" });
  await joinAs.click();
  await expect(page.getByRole("alert")).toBeVisible();
  await expect(joinAs).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(second.url());
  forgive(problems);
});

test("an administrator without drives can name one, and a refused name stays with its reason", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 4\d\d .*\/v1\/drives$/);
  const taken = await client.drive();
  await signIn();
  await page.route("**/v1/drives", (route) =>
    route.request().method() === "GET" ? route.fulfill({ json: { drives: [] } }) : route.continue());
  await page.goto(client.url);
  await page.getByRole("button", { name: "Create a drive" }).click();
  const box = dialog(page);
  const name = box.getByRole("textbox", { name: "Name" });
  await expect(name).toBeFocused();
  await name.fill("   ");
  await name.press("Enter");
  await expect(name).toHaveAccessibleDescription("Enter a name.");
  await name.fill(taken.name);
  await name.press("Enter");
  await expect(name).toHaveAccessibleDescription(`You already have a drive named ${taken.name}.`);
  await expect(name).toBeFocused();
  await expect(name).toHaveValue(taken.name);
  await page.unroute("**/v1/drives");
  await name.fill("Harbour plans");
  await name.press("Enter");
  await expect(box).toHaveCount(0);
  await expect(page).toHaveTitle("Harbour plans - Bonito Drive");
});
