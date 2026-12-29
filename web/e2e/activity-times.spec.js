import { Client, expect, test } from "./helpers.js";

const activity = (page) => page.getByRole("grid", { name: "Activity" });

for (const [locale, timezoneId, offset, width, before, after] of [
  ["en-US", "America/Los_Angeles", "-08:00", 1031, "11:58 PM", "12:03 AM"],
  ["en-GB", "Asia/Kolkata", "+05:30", 640, "23:58", "00:03"],
]) {
  test.describe(`Activity at midnight in ${timezoneId}`, () => {
    test.use({ locale, timezoneId });

    test("the day heading and clock agree and each time has a full spoken date", async ({ page, client, signIn }) => {
      const drive = await client.drive();
      const times = {
        "before.md": new Date(`2021-12-31T23:58:14${offset}`).toISOString(),
        "after.md": new Date(`2022-01-01T00:03:13${offset}`).toISOString(),
      };
      for (const file of Object.keys(times)) {
        await client.send("PUT", `${drive.base}/files/${file}?base=0`, file, { "Bonito-Session": file });
      }
      // Keep the actual commits, placing one on each side of local midnight.
      await page.route(`**${drive.base}/history?*`, async (route) => {
        const response = await route.fetch();
        const json = await response.json();
        for (const change of json.changes) change.time = times[change.entry.path];
        await route.fulfill({ response, json });
      });
      await page.setViewportSize({ width, height: 700 });
      await signIn();
      await page.goto(drive.url("", "activity"));
      const grid = activity(page);
      await expect(grid.locator(".heading")).toHaveText([/Saturday.*2022/, /Friday.*2021/]);
      for (const [file, clock, exact] of [["before.md", before, /Friday.*2021.*:58:14/], ["after.md", after, /Saturday.*2022.*:03:13/]]) {
        const cell = grid.getByRole("row").filter({ hasText: file }).getByRole("gridcell").last();
        const time = cell.locator("time");
        await expect(time).toHaveText(clock);
        await expect(time).toHaveAttribute("datetime", times[file]);
        await expect(time).toHaveAttribute("title", exact);
        await expect(cell).toHaveAccessibleName(await time.getAttribute("title"));
      }
    });
  });
}

test("live work stays relative while saved changes show clocks beyond the first page", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "first.md": "Start" });
  const { rev } = await drive.stat("first.md");
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const agent = new Client({ url: client.url, token: secret });
  for (let i = 1; i <= 201; i++) {
    await agent.send("PUT", `${drive.base}/files/${i}.md?base=0`, "Draft", { "Bonito-Session": `edit-${i}` });
  }
  await signIn();
  await page.goto(drive.url("", "activity"));
  const grid = activity(page);
  const live = grid.getByRole("row").filter({ hasText: "Working on 201.md" });
  await expect(live.locator("time")).toHaveText(/now/i);
  await expect(grid.getByRole("row").filter({ hasText: "Added 201.md" }).locator("time")).toHaveText(/\d+:\d\d/);
  await page.goto(`${drive.url("", "activity")}?item=group%2F${rev}`);
  const first = grid.getByRole("row", { selected: true }).filter({ hasText: "first.md" });
  await expect(first).toBeInViewport();
  await expect(first.locator("time")).toHaveText(/\d+:\d\d/);
  await expect(first.getByRole("gridcell").last()).toHaveAccessibleName(await first.locator("time").getAttribute("title"));
});
