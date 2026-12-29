import { Drive, drivesNav, expect, test } from "./helpers.js";

test.use({ seed: "empty", reducedMotion: "reduce" });

async function waitingPair(client) {
  const drive = await client.drive();
  const draft = async (name) => {
    const { id } = await client.send("POST", drive.base + "/drafts", { name });
    const work = new Drive(client, id, name);
    await work.write(name + ".txt", name);
    return work;
  };
  const one = await draft("Notes");
  const two = await draft("Map");
  return { drive, one, two };
}

for (const tabAway of [false, true]) {
  test(tabAway ? "the next review leaves focus where the reader tabbed" : "the next review gets focus without accepting its change", async ({ page, client, signIn, browserName }) => {
    await page.clock.install();
    const { drive, one, two } = await waitingPair(client);
    const submitted = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && request.url().endsWith("/accept")) submitted.push(new URL(request.url()).pathname);
    });
    await signIn();
    await page.goto(drive.url("", "needs"));
    const title = page.locator(".review .bar-title");
    await expect(title).toHaveText(/^(Map|Notes)$/);
    const [first, second] = await title.textContent() === one.name ? [one, two] : [two, one];
    const accept = page.getByRole("button", { name: "Accept change", exact: true });
    await accept.focus();
    const box = await accept.boundingBox();
    await page.clock.pauseAt(new Date(Date.now() + 10000));
    await page.keyboard.press("Enter");
    const panel = page.locator(".needs-detail");
    await expect(panel).toHaveJSProperty("inert", true);
    await page.clock.runFor(150);
    await expect(title).toHaveText(second.name);
    await expect(panel).toHaveJSProperty("inert", true);
    // A second press and a click in the same place must not approve the next draft.
    await page.keyboard.press("Enter");
    await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
    const away = drivesNav(page).getByRole("link", { name: "Activity", exact: true });
    if (tabAway) {
      await drivesNav(page).getByRole("link", { name: "Files", exact: true }).focus();
      await page.keyboard.press(browserName === "webkit" ? "Alt+Tab" : "Tab");
      await expect(away).toBeFocused();
    }
    await page.clock.runFor(1000);
    await expect(panel).toHaveJSProperty("inert", false);
    const review = page.getByRole("region", { name: "Review of " + second.name });
    await expect(review).toBeVisible();
    await expect(tabAway ? away : review).toBeFocused();
    if (!tabAway) await page.keyboard.press("Enter");
    expect(submitted).toEqual([first.base + "/accept"]);
    expect(await drive.paths()).toEqual([first.name + ".txt"]);
    const pending = await client.send("GET", second.base + "/review");
    expect(pending.changed.map(({ entry }) => entry.path)).toEqual([second.name + ".txt"]);
  });
}
