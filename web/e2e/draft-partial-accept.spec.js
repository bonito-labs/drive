import { Drive, expect, test, toast } from "./helpers.js";
import { disconnect } from "./offline.js";

test.use({ seed: "empty" });

const button = (page, name) => page.getByRole("button", { name, exact: true });
const change = (page, name) => page.getByRole("region", { name, exact: true });
const choose = (page, name) => page.getByRole("checkbox", { name: `Choose ${name}`, exact: true });

async function travel({ page, client, signIn, problems }, files) {
  const drive = await client.drive();
  const { id } = await client.send("POST", `${drive.base}/drafts`, { name: "Travel" });
  const work = new Drive(client, id, "Travel");
  for (const file of files) await work.write(file, "first\n");
  await signIn();
  for (const source of [drive, work]) {
    await page.route(`${client.url}${source.base}/{events,changes}?after=*`, (route) => disconnect(route, problems));
  }
  return { drive, work };
}

for (const revised of [false, true]) {
  test(`accepting part of a draft offers what is left without the feed${revised ? ", also when its writer changed it meanwhile" : ""}`, async ({ page, client, signIn, problems }) => {
    const { drive, work } = await travel({ page, client, signIn, problems }, ["a.txt", "b.txt"]);
    await page.goto(drive.url(work.id, "drafts"));
    const left = change(page, "New b.txt").locator(".line.add");
    await expect(left).toContainText("first");
    await choose(page, "b.txt").uncheck();
    if (revised) await page.route(client.url + work.base + "/accept", async (route) => {
      const response = await route.fetch();
      expect(response.status()).toBe(200);
      await work.write("b.txt", "second\n");
      await route.fulfill({ response });
    }, { times: 1 });
    await button(page, "Accept 1").click();
    await expect(toast(page, "1 change accepted.")).toBeVisible();

    await expect(page.getByText("This draft changed.")).toBeVisible();
    await expect(left).toContainText("first");
    await button(page, "Show the new one").click();
    await expect(change(page, "New a.txt")).toHaveCount(0);
    await expect(left).toContainText(revised ? "second" : "first");
    await expect(page.getByText("0 of 1 chosen")).toBeVisible();
    await expect(button(page, "Accept 0")).toBeDisabled();
    expect(await drive.paths()).toEqual(["a.txt"]);
    expect(await drive.read("a.txt")).toBe("first\n");
    expect(await work.read("b.txt")).toBe(revised ? "second\n" : "first\n");
  });
}
