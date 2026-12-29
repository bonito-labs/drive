import { dialog, expect, link, test, toast } from "./helpers.js";

/** Lets `name` into the drive that `page` shows, through the invite dialog and a second browser. */
async function invite(page, browser, name, problems) {
  await page.getByRole("button", { name: "Invite someone" }).click();
  await dialog(page).getByRole("button", { name: "Make link" }).click();
  const url = await dialog(page).getByRole("group", { name: "Invite link" }).innerText();
  await dialog(page).getByRole("button", { name: "Done" }).click();
  const context = await browser.newContext();
  const other = await context.newPage();
  other.on("pageerror", (error) => problems.seen.push(`page error: ${error.message}`));
  await other.goto(url);
  await other.getByLabel("Your name").fill(name);
  await other.getByRole("button", { name: "Join", exact: true }).click();
  await expect(link(other, "a.txt")).toBeVisible();
  return other;
}

const people = (page) => page.getByRole("list", { name: "People in this drive" });
const role = async (page, name, label) => {
  await people(page).getByRole("button", { name: new RegExp(`^Role of ${name}`) }).click();
  await page.getByRole("menuitemradio", { name: new RegExp(`^${label}:`) }).click();
};

test.describe("people", () => {
  let drive;
  test.beforeEach(async ({ page, client, signIn }) => {
    drive = await client.drive({ "a.txt": "a" });
    await signIn();
    await page.goto(drive.url("", "people"));
  });

  test("an invite link lets one person in, once", async ({ page, browser, problems }) => {
    const other = await invite(page, browser, "Sam Ode", problems);
    await page.reload();
    await expect(people(page).getByRole("listitem").filter({ hasText: "Sam Ode" })).toContainText("Editor");
    await expect(page.getByRole("list", { name: "Open invites" })).toHaveCount(0);
    await other.context().close();
  });

  test("a new role reaches the other person while they look on", async ({ page, browser, problems }) => {
    test.setTimeout(60_000);
    const other = await invite(page, browser, "Vera Holm", problems);
    await expect(other.getByRole("button", { name: "New", exact: true })).toBeVisible();
    await page.reload();
    await role(page, "Vera Holm", "Viewer");
    await expect(toast(page, "Vera Holm is now a viewer.")).toBeVisible();
    await expect(other.getByRole("button", { name: "New", exact: true })).toHaveCount(0, { timeout: 20_000 });
    await expect(other.getByTitle("You can look, but not change anything here.")).toBeVisible();
    await role(page, "Vera Holm", "Editor");
    await expect(other.getByRole("button", { name: "New", exact: true })).toBeVisible({ timeout: 20_000 });
    await other.context().close();
  });

  test("a removed member loses the drive without a reload", async ({ page, browser, problems }) => {
    test.setTimeout(60_000);
    const other = await invite(page, browser, "Rui Paz", problems);
    await page.reload();
    await people(page).getByRole("button", { name: "Remove Rui Paz" }).click();
    await dialog(page).getByRole("button", { name: "Remove", exact: true }).click();
    await expect(people(page).getByRole("listitem")).toHaveCount(1);
    await expect(other.getByRole("heading", { name: /You cannot open this drive|You have no drives yet/ })).toBeVisible({ timeout: 20_000 });
    await expect(link(other, "a.txt")).toHaveCount(0);
    await other.context().close();
  });

  test("only a second owner unlocks leaving or changing your own role", async ({ page, client, problems }) => {
    const leave = people(page).getByRole("button", { name: "Leave this drive" });
    const mine = people(page).getByRole("button", { name: /^Role of Ana Ruiz/ });
    const handoff = page.getByText("Make someone else an owner before you leave or change your role.");
    await expect(people(page).getByText("Owner", { exact: true })).toBeVisible();
    await expect(leave).toHaveCount(0);
    await expect(mine).toHaveCount(0);
    await expect(handoff).toHaveCount(0);
    const { members } = await client.send("GET", "/v1/drives/Field%20notes/members");
    const tom = members.find(({ user }) => user.name === "Tom Becker");
    const change = (role) => client.send("PUT", drive.base + "/members/" + tom.user.id, { role });
    await change("editor");
    await page.evaluate(() => dispatchEvent(new Event("focus")));
    await expect(handoff).toBeVisible();
    await expect(leave).toHaveCount(0);
    await expect(mine).toHaveCount(0);

    await role(page, "Tom Becker", "Owner");
    await dialog(page).getByRole("button", { name: "Make owner" }).click();
    await expect(mine).toBeVisible();
    await expect(handoff).toHaveCount(0);

    // Another owner can step down while either confirmation is on screen.
    problems.allow(/status of 4\d\d/);
    await leave.click();
    await change("editor");
    await dialog(page).getByRole("button", { name: "Leave drive" }).click();
    await expect(dialog(page).getByRole("alert")).toContainText(/owner/i);
    await page.keyboard.press("Escape");
    await expect(handoff).toBeVisible();
    await change("owner");
    await page.evaluate(() => dispatchEvent(new Event("focus")));
    await mine.click();
    await page.getByRole("menuitemradio", { name: /^Editor:/ }).click();
    await change("editor");
    await dialog(page).getByRole("button", { name: "Become an editor" }).click();
    await expect(dialog(page).getByRole("alert")).toContainText(/owner/i);
    await page.keyboard.press("Escape");
    await expect(handoff).toBeVisible();
    await page.reload();
    await expect(people(page).getByText("Owner", { exact: true })).toBeVisible();
    await expect(mine).toHaveCount(0);
    await expect(leave).toHaveCount(0);
    expect(await drive.read("a.txt")).toBe("a");
  });
});
