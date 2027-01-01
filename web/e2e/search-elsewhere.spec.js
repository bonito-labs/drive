import { Client, expect, test } from "./helpers.js";

test.use({
  seed: "empty",
  client: async ({ viewerServer }, use) => use(new Client(viewerServer)),
});

test("a search says which other drives have the words, and goes there", async ({ page, client, signIn }) => {
  const here = await client.drive({ "a.md": "Nothing much" });
  const there = await client.drive({ "Retail terms.md": "Thirty days", "Notes/b.md": "Ask about the retail discount" });
  await client.drive({ "c.md": "Other words" });
  await signIn();
  await page.goto(here.url());
  await page.getByRole("searchbox").fill("retail");
  await expect(page.getByText(`Nothing in ${here.name} matches “retail”`)).toBeVisible();
  const results = page.getByRole("region", { name: "Search results" });
  const others = results.getByRole("listitem");
  await expect(others).toHaveText([new RegExp(`${there.name}\\s*2 files`)]);
  await others.getByRole("link").click();
  await expect(page).toHaveURL(there.url("", "search") + "?q=retail");
  await expect(page.getByRole("searchbox")).toHaveValue("retail");
  await expect(page.getByRole("grid", { name: "Results" }).getByRole("link", { name: "Retail terms.md" })).toBeVisible();
  // Part of a word is found in names only.
  await page.goto(here.url());
  await page.getByRole("searchbox").fill("etai");
  await expect(others).toHaveText([new RegExp(`${there.name}\\s*1 file$`)]);
});

test("a slow drive keeps its place without delaying other matches or requesting a sixth", async ({ page, client, signIn }) => {
  const here = await client.drive({ "Here.md": "Nothing much" });
  const ids = new Set();
  for (let i = 0; i < 7; i++) ids.add((await client.drive({ "Orbit.md": "Notes" })).id);
  const { drives } = await client.send("GET", "/v1/drives");
  const peers = drives.filter(({ id }) => ids.has(id));
  const { promise: held, resolve: release } = Promise.withResolvers();
  const searched = [];
  await page.route("**/v1/drives/*/search", async (route) => {
    const id = new URL(route.request().url()).pathname.split("/").at(-2);
    if (ids.has(id)) searched.push(id);
    if (id === peers[0].id) await held;
    await route.continue();
  });
  await signIn();
  const links = page.getByRole("region", { name: "Search results" }).getByRole("listitem").getByRole("link");
  try {
    await page.goto(here.url("", "search") + "?q=orbit");
    await expect(links).toHaveText(peers.slice(1, 5).map(({ name }) => name));
  } finally {
    release();
  }
  await expect(links).toHaveText(peers.slice(0, 5).map(({ name }) => name));
  expect(searched.sort()).toEqual(peers.slice(0, 5).map(({ id }) => id).sort());
});

test("the chosen result stays in view when the other drives appear below", async ({ page, client, signIn }) => {
  const here = await client.drive(Object.fromEntries(Array.from({ length: 60 }, (_, i) => [`Buoy ${i}.md`, "a"])));
  const there = await client.drive({ "Buoy.md": "a" });
  const { promise: held, resolve: release } = Promise.withResolvers();
  await page.route(`**${there.base}/search`, async (route) => { await held; await route.continue(); });
  await signIn();
  await page.goto(here.url("", "search"));
  await page.getByRole("searchbox").fill("buoy");
  const results = page.getByRole("grid", { name: "Results" });
  try {
    await expect(page.getByText(/^60 names/)).toBeAttached();
    await page.getByRole("searchbox").press("ArrowDown");
    await page.keyboard.press("End");
    await expect(results.locator(":focus")).toBeInViewport({ ratio: 1 });
  } finally {
    release();
  }
  await expect(page.getByRole("region", { name: "Search results" }).getByRole("listitem")).toContainText(there.name);
  await expect(results.getByRole("row", { selected: true })).toBeInViewport({ ratio: 0.9 });
});
