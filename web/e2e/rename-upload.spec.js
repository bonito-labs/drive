import { expect, link, test } from "./helpers.js";

for (const [name, arrived] of [["had arrived", true], ["had not arrived", false]]) {
  test(`a folder renamed as an answer is lost stays renamed; the commit ${name}`, async ({ page, client, signIn, problems }) => {
    problems.allow(/Failed to load resource|access control checks|Blocked by Web Inspector/);
    const drive = await client.drive({ "trip/first.txt": "1" });
    await signIn();
    await page.goto(drive.url("trip"));
    await expect(link(page, "first.txt")).toBeVisible();

    let dropped = false;
    await page.route("**/commits", async (route) => {
      if (dropped) return route.continue();
      dropped = true;
      if (arrived) await route.fetch();
      const { id, rev } = await drive.stat("trip");
      await drive.commit([{ kind: "move", id, path: "trip", base: rev, to: "holiday" }]);
      await route.abort("connectionfailed");
    });
    await page.getByRole("button", { name: "New", exact: true }).click();
    const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
    await chooser.setFiles([{ name: "late.txt", mimeType: "text/plain", buffer: Buffer.from("made it") }]);
    await expect(page.getByRole("region", { name: "Uploads" })).toContainText("Done");
    expect(dropped).toBe(true);
    expect(await drive.paths()).toEqual(["holiday/", "holiday/first.txt", "holiday/late.txt"]);
    expect(await drive.read("holiday/late.txt")).toBe("made it");
  });
}
