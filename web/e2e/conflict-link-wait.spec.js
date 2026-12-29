import { expect, test } from "./helpers.js";

test.use({ seed: "empty" });

async function plan(client) {
  const drive = await client.drive({ "plan.txt": "Monday" });
  const { rev } = await drive.stat("plan.txt");
  await drive.write("plan.txt", "Tuesday\n");
  const { copy } = await client.send("PUT", `${drive.base}/files/plan.txt?base=${rev}&on_conflict=copy`, "Wednesday\n");
  return { drive, target: drive.url(`conflict/${copy.id}`, "needs") };
}

test("a direct comparison waits for the versions before saying it is settled", async ({ page, client, signIn }) => {
  const { drive, target } = await plan(client);
  await signIn();
  const pause = Promise.withResolvers();
  await page.route((url) => url.pathname === `${drive.base}/entries` && url.searchParams.get("glob") === "* (conflict *", async (route) => {
    await pause.promise;
    await route.continue();
  }, { times: 1 });
  const detail = page.locator(".needs-detail");
  try {
    await page.goto(target);
    const checking = detail.getByText("Checking versions", { exact: true });
    const settled = detail.getByText("This is settled", { exact: true });
    await expect(checking.or(settled)).toBeVisible();
    expect(await settled.count()).toBe(0);
    await expect(checking).toBeVisible();
    await expect(page.getByText("Nothing needs you")).toHaveCount(0);
  } finally {
    pause.resolve();
  }
  await expect(detail.locator(".line.del .src")).toHaveText("Tuesday");
  await expect(detail.locator(".line.add .src")).toHaveText("Wednesday");
  await expect(detail.getByRole("group", { name: "Which to keep" })).toBeVisible();
});

test("a failed check can be retried without leaving the requested version", async ({ page, client, signIn, problems }) => {
  const { drive, target } = await plan(client);
  await page.setViewportSize({ width: 640, height: 650 });
  await signIn();
  problems.allow(/status of 500 .*\/entries\?.*glob=/);
  await page.route((url) => url.pathname === `${drive.base}/entries` && url.searchParams.get("glob") === "* (conflict *",
    (route) => route.fulfill({ status: 500 }), { times: 1 });
  await page.goto(target);
  const detail = page.locator(".needs-detail");
  await expect(detail.getByText("This is settled").or(detail.getByRole("alert"))).toBeVisible();
  expect(await detail.getByText("This is settled").count()).toBe(0);
  await detail.getByRole("button", { name: "Try again" }).click();
  await expect(detail.getByRole("alert")).toHaveCount(0);
  await expect(detail.locator(".line.add .src")).toHaveText("Wednesday");
  await expect(page).toHaveURL(target);
});
