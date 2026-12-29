import { dialog, expect, test } from "./helpers.js";

test.use({ seed: "empty", reducedMotion: "reduce" });

const button = (page, name) => dialog(page).getByRole("button", { name });

// Delay the optional status read. Invitations still go to the real test server.
// Never send a request that would change how that server can be reached.
async function withStatus(page, client, signIn, check, state = "local") {
  const drive = await client.drive();
  const pause = Promise.withResolvers();
  let pending = false, writes = 0;
  await signIn();
  await page.goto(drive.url("", "people"));
  await page.route("**/v1/server", async (route) => {
    if (route.request().method() !== "GET") {
      writes++;
      return route.abort();
    }
    const response = await route.fetch();
    pending = true;
    await pause.promise;
    if (state === "failed") return route.fulfill({ status: 500 });
    if (state === "shared") return route.fulfill({ response, json: { ...await response.json(), share: true } });
    await route.fulfill({ response });
  });
  try {
    await page.getByRole("button", { name: "Invite someone" }).click();
    await expect.poll(() => pending).toBe(true);
    await check(pause.resolve);
    await expect(dialog(page).getByRole("group", { name: "Invite link" })).toBeVisible();
    const { invites } = await client.send("GET", drive.base + "/invites");
    expect(invites).toMatchObject([{ role: "editor" }]);
  } finally {
    pause.resolve();
    expect(writes).toBe(0);
  }
}

for (const width of [1280, 640]) {
  test(`Make link stays under the pointer when network access appears at ${width}px`, async ({ page, client, signIn }) => {
    await page.setViewportSize({ width, height: width === 640 ? 568 : 720 });
    await withStatus(page, client, signIn, async (release) => {
      const make = button(page, "Make link");
      await expect(make).toBeInViewport({ ratio: 1 });
      const before = await make.boundingBox();
      const x = before.x + before.width / 2, y = before.y + before.height / 2;
      await page.mouse.move(x, y);
      release();
      await expect(button(page, "Let others in…")).toBeVisible();
      const after = await make.boundingBox();
      await page.mouse.click(x, y);
      expect(after).toEqual(before);
    });
  });
}

test("an invitation can be made while network information is unavailable", async ({ page, client, signIn }) => {
  await withStatus(page, client, signIn, async () => {
    await button(page, "Make link").press("Enter");
  });
});

for (const state of ["shared", "failed"]) {
  test(`Make link remains available with a ${state} server status`, async ({ page, client, signIn, problems }) => {
    if (state === "failed") problems.allow(/status of 500 .*\/v1\/server$/);
    await page.setViewportSize({ width: 640, height: 568 });
    await withStatus(page, client, signIn, async (release) => {
      const make = button(page, "Make link");
      const before = await make.boundingBox();
      release();
      if (state === "failed") await expect(dialog(page).getByRole("alert")).toContainText(/network access/i);
      else await expect(dialog(page)).toContainText("One person can use this link.");
      await expect(button(page, "Let others in…")).toHaveCount(0);
      expect(await make.boundingBox()).toEqual(before);
      await make.press("Enter");
    }, state);
  });
}

test("reviewing network access leaves the invitation and sharing alone", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 568 });
  await withStatus(page, client, signIn, async (release) => {
    release();
    const network = button(page, "Let others in…");
    await network.press("Enter");
    const review = page.getByRole("dialog", { name: "Allow network access?" });
    await expect(review).toContainText("Other devices on your network or VPN will be able to reach this server.");
    await expect(review.getByRole("button", { name: "Allow network access" })).toBeInViewport({ ratio: 1 });
    await page.keyboard.press("Escape");
    await expect(network).toBeFocused();
    await button(page, "Make link").press("Enter");
  });
});
