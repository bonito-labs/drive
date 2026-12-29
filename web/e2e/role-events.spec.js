import { expect, link, test } from "./helpers.js";

// Observe the app's real stream without adding a second connection.
function observeAccess() {
  window.accessEvents = [];
  window.EventSource = class extends EventSource {
    constructor(...args) {
      super(...args);
      this.addEventListener("open", () => { window.connected = true; });
      this.addEventListener("access", (event) => window.accessEvents.push(event.data));
    }
  };
}

test("only the new owner hears about a role change, even when both roles can write", async ({ page, browser, client, signIn, problems }) => {
  const drive = await client.drive({ "a.txt": "a" });
  const { url } = await client.send("POST", drive.base + "/invites", { role: "editor" });
  await signIn();
  await page.addInitScript(observeAccess);
  await page.goto(drive.url());
  await page.waitForFunction(() => window.connected);

  const other = await browser.newPage();
  other.on("pageerror", (error) => problems.seen.push(error.message));
  await other.goto(url);
  await other.getByLabel("Your name").fill("Nia Soto");
  await other.getByRole("button", { name: "Join", exact: true }).click();
  await expect(link(other, "a.txt")).toBeVisible();
  await other.addInitScript(observeAccess);
  await other.goto(drive.url("", "people"));
  await other.waitForFunction(() => window.connected);
  const invite = other.getByRole("button", { name: "Invite someone" });
  await expect(other.getByRole("list", { name: "People in this drive" })).toBeVisible();
  await expect(invite).toHaveCount(0);

  const { members } = await client.send("GET", drive.base + "/members");
  const editor = members.find((member) => member.role === "editor");
  const member = drive.base + "/members/" + editor.user.id;
  await client.send("PUT", member, { role: "owner" });
  await expect(invite).toBeVisible();
  await client.send("PUT", member, { role: "editor" });
  await expect(invite).toHaveCount(0);
  await drive.write("b.txt", "b");
  await expect(link(page, "b.txt")).toBeVisible();
  expect(await other.evaluate(() => window.accessEvents)).toEqual(["{}", "{}"]);
  expect(await page.evaluate(() => window.accessEvents)).toEqual([]);
  await other.close();
});
