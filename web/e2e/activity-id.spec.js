import { expect, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

const link = (page) => page.locator(".activity-detail").getByRole("link", { name: "plan.txt" });

test("Activity opens the selected file if a move reuses its path during navigation", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Original" });
  const { id, rev } = await drive.stat("plan.txt");
  await signIn();
  await page.goto(drive.url("", "activity"));
  await expect(link(page)).toBeVisible();
  const pending = Promise.withResolvers();
  await page.route((url) => url.pathname === drive.base + "/stat" && url.searchParams.get("id") === id,
    async (route) => pending.resolve({ route, response: await route.fetch() }), { times: 1 });
  await link(page).click();
  const { route, response } = await pending.promise;
  try {
    await drive.commit([{ kind: "move", id, base: rev, to: "kept.txt" }]);
    await drive.write("plan.txt", "Replacement");
  } finally {
    await route.fulfill({ response });
  }
  await expect(page).toHaveURL(`${drive.url("kept.txt")}?v=${rev}`);
  await expect(page.locator(".file-body .code")).toHaveText("Original");
  await page.reload();
  await expect(page.locator(".file-body .code")).toHaveText("Original");
});

test("Activity rejects a different file in the lookup and in a comparison", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Original" });
  const { id } = await drive.stat("plan.txt");
  await signIn();
  await page.route(`**${drive.base}/manifest?*`, async (route) => {
    const response = await route.fetch();
    const data = await response.json();
    data.entry.id = id + "-other";
    await route.fulfill({ response, json: data });
  });
  await page.goto(drive.url("", "activity"));
  await expect(page.locator(".activity-detail").getByRole("alert")).toContainText("different version");
  await expect(page.locator(".activity-detail .diff")).toHaveCount(0);
  await page.route(`**${drive.base}/stat?id=*`, async (route) => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...await response.json(), id: id + "-other" } });
  });
  await link(page).click();
  await expect(toast(page, "different file")).toBeVisible();
  await expect(page).toHaveURL((url) => url.pathname === `/activity/${drive.id}`);
});
