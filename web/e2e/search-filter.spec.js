import { expect, link, row, test } from "./helpers.js";

const filters = (page) => page.getByRole("toolbar", { name: "Filter results" });
const filter = (page, name) => filters(page).getByRole("button", { name, exact: true });
const names = (page) => page.getByRole("grid", { name: "Results" }).getByRole("link");

const notes = {
  "Tide charts/": "",
  "Tide forecast.md": "Sunny",
  "Tide tables.md": "A tide at sunrise",
  "Plans/Fieldwork.txt": "Low tide in the afternoon",
  "Archive.txt": "Ancient",
};

test("filter overlapping matches without another search or a history step", async ({ page, client, signIn }) => {
  const drive = await client.drive(notes);
  await signIn();
  await page.goto(drive.url());
  const field = page.getByRole("searchbox");
  const requests = [];
  page.on("request", (request) => {
    if (request.url().startsWith(client.url + drive.base) && /\/search$|\/grep$|\/entries\?.*glob=/.test(request.url())) requests.push(request.url());
  });
  await field.fill("tide");
  await expect(page.getByText("3 names, 2 files with matching text")).toBeAttached();
  const initial = [...requests];
  expect(initial.length).toBeGreaterThan(1);
  await expect(names(page)).toHaveCount(4);
  await link(page, "Tide tables.md").click();
  await filter(page, "Contents").click();
  await expect(names(page)).toHaveCount(2);
  await expect(link(page, "Fieldwork.txt")).toBeVisible();
  await expect(row(page, "Tide tables.md")).toHaveAttribute("aria-selected", "true");
  await filter(page, "Names").click();
  await expect(names(page)).toHaveText(["Tide charts", "Tide forecast.md", "Tide tables.md"]);
  await expect(row(page, "Tide tables.md")).toHaveAttribute("aria-selected", "true");
  await filter(page, "Folders").click();
  await expect(names(page)).toHaveText(["Tide charts"]);
  await expect(page.locator(".split-detail")).toContainText("This folder is empty");
  await filter(page, "All").click();
  await expect(row(page, "Tide charts")).toHaveAttribute("aria-selected", "true");
  await expect(names(page)).toHaveCount(4);
  expect(requests).toEqual(initial);
  await page.goBack();
  await expect(page).toHaveURL(drive.url());
});

for (const width of [640, 1280]) {
  test("filter labels line up with the results under them at " + width + "px", async ({ page, client, signIn }) => {
    const drive = await client.drive(notes);
    await signIn();
    await page.setViewportSize({ width, height: 700 });
    await page.goto(drive.url("", "search") + "?q=tide");
    await expect(filter(page, "All")).toBeVisible();
    await expect(names(page)).toHaveCount(4);
    const [label, icon] = await page.evaluate(() => {
      const text = document.createRange();
      text.selectNodeContents(document.querySelector(".result-filters button").firstChild);
      return [text.getBoundingClientRect().left, document.querySelector(".results .row .icon").getBoundingClientRect().left];
    });
    expect(Math.abs(label - icon)).toBeLessThan(.6);
  });

  test("Back keeps the filtered result and the next search starts fresh at " + width + "px", async ({ page, client, signIn }) => {
    const drive = await client.drive(notes);
    await page.setViewportSize({ width, height: 400 });
    await signIn();
    await page.goto(drive.url("", "search") + "?q=tide");
    await expect(filter(page, "All")).toHaveAttribute("aria-pressed", "true");
    for (const label of ["All", "Names", "Contents", "Folders"]) await expect(filter(page, label)).toBeInViewport({ ratio: 1 });
    await filter(page, "All").press("ArrowRight");
    await expect(filter(page, "Names")).toBeFocused();
    await page.keyboard.press("ArrowRight");
    await expect(filter(page, "Contents")).toHaveAttribute("aria-pressed", "true");
    await expect(names(page)).toHaveCount(2);
    const filtered = page.url();
    await page.keyboard.press("ArrowDown");
    const results = page.getByRole("grid", { name: "Results" });
    await expect(results).toBeFocused();
    await page.keyboard.press("End");
    const last = await names(page).last().textContent();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(drive.url(last === "Fieldwork.txt" ? "Plans/Fieldwork.txt" : last));
    await page.goBack();
    await expect(page).toHaveURL(filtered);
    await expect(filter(page, "Contents")).toHaveAttribute("aria-pressed", "true");
    await expect(row(page, last)).toBeFocused();
    await expect(row(page, last)).toBeInViewport();
    await page.getByRole("searchbox").fill("archive");
    await expect(names(page)).toHaveText(["Archive.txt"]);
    await expect(filter(page, "All")).toHaveAttribute("aria-pressed", "true");
  });
}

test("a folder filter never widens the search or leaves an unrelated preview behind", async ({ page, client, signIn }) => {
  const drive = await client.drive(notes);
  await page.setViewportSize({ width: 760, height: 500 });
  await signIn();
  await page.goto(drive.url("Plans", "search") + "?q=tide");
  await expect(names(page)).toHaveText(["Fieldwork.txt"]);
  const folders = filter(page, "Folders");
  const start = await folders.boundingBox();
  await folders.click();
  await expect(page.getByRole("heading", { name: "No matching folders" })).toBeVisible();
  expect(await folders.boundingBox()).toEqual(start);
  await expect(page.locator(".split-detail")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Search entire drive" })).toBeVisible();
  await page.getByRole("button", { name: "Show all results" }).click();
  await expect(names(page)).toHaveText(["Fieldwork.txt"]);
  await expect(page).toHaveURL(drive.url("Plans", "search") + "?q=tide");
  await filter(page, "Folders").click();
  await page.getByRole("button", { name: "Search entire drive" }).click();
  await expect(names(page)).toHaveText(["Tide charts"]);
  await page.reload();
  await expect(filter(page, "Folders")).toHaveAttribute("aria-pressed", "true");
  await expect(names(page)).toHaveText(["Tide charts"]);
});

test("searching further can fill an empty text filter without losing the folder scope", async ({ client, page, signIn }) => {
  const drive = await client.drive({ "Archive/2026 := notes.txt": "First", "Archive/rules.txt": "sum := 5" });
  const hit = await drive.stat("Archive/rules.txt");
  const pages = [];
  await page.route("**/grep", (route) => {
    const { cursor, folder } = route.request().postDataJSON();
    pages.push([folder, cursor || ""]);
    return route.fulfill({ json: cursor
      ? { matches: [{ ...hit, text: "sum := 5" }], complete: true }
      : { matches: [], complete: false, cursor: "next" } });
  });
  await signIn();
  await page.goto(drive.url("Archive", "search") + "?q=%3A%3D&match=contents");
  const more = page.getByRole("button", { name: "Search further" });
  await expect(more).toBeVisible();
  await expect(page.getByText("No matches inside files")).toHaveCount(0);
  await expect(names(page)).toHaveCount(0);
  await more.click();
  await expect(names(page)).toHaveText(["rules.txt"]);
  await expect(more).toHaveCount(0);
  await expect(filter(page, "Contents")).toHaveAttribute("aria-pressed", "true");
  expect(pages).toEqual([["Archive", ""], ["Archive", "next"]]);
});

test("other drives and coverage notes leave room to browse the current results", async ({ page, client, signIn }) => {
  const drive = await client.drive(Object.fromEntries(Array.from({ length: 38 }, (_, i) => [`Index ${i}.txt`, "marks := 3"])));
  for (let i = 0; i < 5; i++) await client.drive({ "Index.txt": "one" });
  await page.route(`**${drive.base}/search`, (route) => route.fulfill({ json: { hits: [], unread: 2 } }));
  await page.route(`**${drive.base}/grep`, (route) => route.fulfill({ json: { matches: [], skipped: 4, complete: false, cursor: "next" } }));
  await page.setViewportSize({ width: 640, height: 400 });
  await signIn();
  await page.goto(drive.url("", "search") + "?q=index");
  const others = page.getByRole("region", { name: "Search results" }).getByRole("listitem");
  await expect(others).toHaveCount(5);
  await expect(names(page).first()).toBeInViewport({ ratio: 1 });
  await page.getByRole("searchbox").press("ArrowDown");
  await page.keyboard.press("End");
  await expect(page.getByRole("row", { selected: true })).toBeInViewport({ ratio: 1 });
  await expect(page.getByRole("button", { name: "Search further" })).toBeInViewport();
  await others.last().getByRole("link").focus();
  await expect(others.last()).toBeInViewport({ ratio: 0.9 });
  await expect(filters(page)).toBeInViewport({ ratio: 1 });
});
