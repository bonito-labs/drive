import { expect, link, test } from "./helpers.js";

for (const change of ["renamed", "replaced", "trashed"]) {
  test(`an upload does not make its folder again when it is ${change} as the files are sent`, async ({ page, client, signIn, problems }) => {
    const drive = await client.drive({ "trip/first.txt": "1" });
    const chosen = await drive.stat("trip");
    await signIn();
    await page.goto(drive.url());
    await link(page, "trip").dblclick();
    await expect(link(page, "first.txt")).toBeVisible();
    problems.allow(new RegExp("status of 409 .*" + drive.base + "/commits$"));
    if (change === "trashed") problems.allow(new RegExp("status of 404 .*" + drive.base + "/stat\\?id=" + chosen.id + "$"));

    await page.route(`**${drive.base}/commits`, async (route) => {
      const { id, rev } = await drive.stat("trip");
      if (change === "trashed") {
        const { seq } = await client.send("GET", drive.base);
        await drive.commit([{ kind: "delete", id, base: seq }]);
      } else {
        await drive.commit([{ kind: "move", id, base: rev, to: "holiday" }, ...(change === "replaced" ? [{ kind: "mkdir", path: "trip" }] : [])]);
      }
      await route.continue();
    }, { times: 1 });

    await page.getByRole("button", { name: "New", exact: true }).click();
    const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
    await chooser.setFiles({ name: "late.txt", mimeType: "text/plain", buffer: Buffer.from("made it") });

    const row = page.getByRole("region", { name: "Uploads" }).getByRole("group", { name: "late.txt" });
    await expect(row).toContainText(change === "trashed" ? "moved to the trash" : "Done");
    expect(await drive.paths()).toEqual({
      renamed: ["holiday/", "holiday/first.txt", "holiday/late.txt"],
      replaced: ["holiday/", "holiday/first.txt", "holiday/late.txt", "trip/"],
      trashed: [],
    }[change]);
    if (change !== "trashed") {
      expect((await drive.stat("holiday/late.txt")).parent).toBe(chosen.id);
      expect(await drive.read("holiday/late.txt")).toBe("made it");
    }
  });
}
