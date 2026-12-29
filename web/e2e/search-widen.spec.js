import { expect, link, row, test } from "./helpers.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });

test("there is no divider to drag until the folder has something to preview", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Proofs/": "" });
  await signIn();
  await page.goto(drive.url("Proofs"));
  await expect(page.getByText("This folder is empty")).toBeVisible();
  const divider = page.getByRole("separator", { name: "Width of the list" });
  await expect(divider).toHaveCount(0);
  await drive.write("Proofs/Leaf.txt", "New content");
  await link(page, "Leaf.txt").click();
  await expect(divider).toBeVisible();
  await expect(page.locator(".split-detail")).toContainText("New content");
});

test("folder search finishes looking before offering a wider search", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Proofs/Leaf.txt": "Leaf" });
  await signIn();
  await page.route("**/grep", (route) => {
    const cursor = route.request().postDataJSON().cursor;
    return route.fulfill({ json: { matches: [], complete: !!cursor, cursor: cursor ? "" : "next" } });
  });
  await page.goto(drive.url("Proofs", "search") + "?q=missing");
  const more = button(page, "Search further");
  await expect(more).toBeVisible();
  await expect(button(page, "Edit search")).toHaveCount(0);
  await more.click();
  await expect(button(page, "Edit search")).toBeVisible();
  await expect(more).toHaveCount(0);
});

test("View options stays beside New across folders and fits in a narrow list", async ({ page, client, signIn }) => {
  const folder = "Catalog/Proofs";
  const drive = await client.drive({ [folder + "/Leaf.txt"]: "a", [folder + "/Plan.txt"]: "a longer note" });
  await signIn();
  await page.setViewportSize({ width: 1200, height: 720 });
  await page.goto(drive.url());
  await expect(link(page, "Catalog")).toBeVisible();
  const view = button(page, "View options");
  await expect(view).toBeVisible();
  const x = (await view.boundingBox()).x;
  await page.goto(drive.url(folder));
  await link(page, "Leaf.txt").click();
  await expect(view).toBeVisible();
  expect((await view.boundingBox()).x).toBe(x);
  await view.press("Enter");
  await page.getByRole("menuitemradio", { name: "Size" }).press("Enter");
  await expect(page.getByRole("grid").getByRole("link")).toHaveText(["Plan.txt", "Leaf.txt"]);
  await expect(row(page, "Leaf.txt")).toHaveAttribute("aria-selected", "true");
  await page.setViewportSize({ width: 641, height: 640 });
  await expect(view).toBeHidden();
  await button(page, "Folder actions").click();
  await page.getByRole("menuitem", { name: "View options…" }).click();
  await expect(page.getByRole("menuitemradio", { name: "Size" })).toHaveAttribute("aria-checked", "true");
  await page.getByRole("menuitem", { name: "Hide preview pane" }).click();
  await expect(view).toBeVisible();
  await expect(row(page, "Leaf.txt")).toHaveAttribute("aria-selected", "true");
});

test("a narrow window keeps the drive action reachable with a long name and explains one-letter searches", async ({ client, signIn, page }) => {
  const drive = await client.drive({ "Proofs/Leaf.txt": "Zebra" });
  const name = "Production archive and publishing specifications";
  await client.send("PATCH", drive.base, { name });
  await signIn();
  await page.setViewportSize({ width: 640, height: 460 });
  await page.goto(drive.url("Proofs", "search") + "?q=z");
  await expect(page.getByText("Type at least two characters to search inside files.")).toBeVisible();
  const widen = button(page, "Search all of " + name);
  await expect(widen).toBeInViewport({ ratio: 1 });
  await expect(button(page, "Edit search")).toBeInViewport({ ratio: 1 });
  await button(page, "Edit search").press("Enter");
  await page.keyboard.type("ze");
  await expect(row(page, "Leaf.txt")).toBeVisible();
});

for (const width of [640, 1152]) {
  test(`a missed folder search can find the same words elsewhere at ${width}px`, async ({ client, signIn, page }) => {
    const drive = await client.drive({ "Proofs/Cover.txt": "Draft", "Orders/Ticket.txt": "Gold foil" });
    await signIn();
    await page.setViewportSize({ width, height: 568 });
    await page.goto(drive.url("Proofs"));
    await button(page, "Folder actions").click();
    await page.getByRole("menuitem", { name: "Search this folder" }).click();
    const input = page.getByRole("searchbox");
    await input.fill("gold foil");
    await expect(page.getByRole("heading", { name: /Nothing in Proofs/ })).toBeVisible();
    await expect(page.getByRole("separator", { name: "Width of the list" })).toHaveCount(0);
    const widen = page.getByRole("button", { name: "Search all of " + drive.name });
    await expect(widen).toBeInViewport({ ratio: 1 });
    await widen.click();
    await expect(input).toHaveValue("gold foil");
    await expect(input).toBeFocused();
    await expect(row(page, "Ticket.txt")).toBeVisible();
    await page.goBack();
    await expect(page).toHaveURL(drive.url("Proofs"));
  });

  test(`a long missed query can be replaced in one step at ${width}px`, async ({ client, signIn, page }) => {
    const drive = await client.drive({ "Proofs/Cover.txt": "Draft" });
    await signIn();
    await page.setViewportSize({ width, height: 460 });
    const word = "unbroken".repeat(22);
    await page.goto(drive.url("", "search") + "?q=" + word);
    const edit = button(page, "Edit search");
    await expect(edit).toBeInViewport({ ratio: 1 });
    const results = page.getByRole("region", { name: "Search results" });
    expect(await results.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    await edit.click();
    const input = page.getByRole("searchbox");
    await expect(input).toBeFocused();
    expect(await input.evaluate((el) => [el.selectionStart, el.selectionEnd])).toEqual([0, word.length]);
    await page.keyboard.type("draft");
    await expect(input).toHaveValue("draft");
    await expect(row(page, "Cover.txt")).toBeVisible();
  });
}
