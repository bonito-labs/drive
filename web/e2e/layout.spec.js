import { expect, link, test } from "./helpers.js";

const SCREENS = [
  "", "Plan", "Odd%20names", "README.md", "Surveys/2026/readings.csv", "Scripts/collect.py", "Media/station%204.jpg",
  "Permits/site%20permit.pdf", "Plan/Roadmap.md?v=0",
];
const VIEWS = ["search", "activity", "trash", "needs", "conflicts", "people", "access"];

/** Interactive elements a screen reader would announce with nothing but their role. */
const unnamed = (page) => page.evaluate(() => {
  const text = (node) => {
    if (node.nodeType === Node.TEXT_NODE) return node.textContent;
    if (node.nodeType !== Node.ELEMENT_NODE || node.getAttribute("aria-hidden") === "true") return "";
    return node.getAttribute("aria-label") ?? node.getAttribute("alt") ?? [...node.childNodes].map(text).join("");
  };
  const name = (el) => [
    el.getAttribute("aria-label"),
    el.getAttribute("aria-labelledby")?.split(" ").map((id) => document.getElementById(id)?.textContent).join(" "),
    ...[...(el.labels ?? [])].map(text),
    ["INPUT", "SELECT", "TEXTAREA"].includes(el.tagName) ? "" : text(el),
    el.getAttribute("title"),
    el.getAttribute("placeholder"),
  ].some((value) => value?.trim());
  const all = document.querySelectorAll("a[href], button, input, select, textarea, audio, video, iframe, [role=button], [role=slider], [role=menuitem], [role=row][tabindex]");
  return [...all].filter((el) => el.checkVisibility() && !el.disabled && !["AUDIO", "VIDEO"].includes(el.tagName) && !name(el)).map((el) => el.outerHTML.slice(0, 160));
});

async function screens(page, client, server) {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  const { changes } = await client.send("GET", `/v1/drives/${id}/history?path=Plan%2FRoadmap.md`);
  return [
    ...SCREENS.map((path) => `${server.url}/files/${id}/${path.replace("v=0", `v=${changes.at(-1).entry.rev}`)}`),
    ...VIEWS.map((view) => `${server.url}/${view}/${id}`),
    `${server.url}/device#ABCD-EFGH`, `${server.url}/join#nothing`,
  ];
}

async function ready(page) {
  await page.waitForLoadState("load");
  await expect(page.locator("#app > *").first()).toBeVisible();
  await expect(page.locator(".loading")).toHaveCount(0);
}

for (const scheme of ["light", "dark"]) {
  test(`${scheme}, 640 px: no screen scrolls sideways, every control has a name`, async ({ page, client, server, signIn, problems }) => {
    problems.allow(/status of 40[0-9]/);
    await page.setViewportSize({ width: 640, height: 780 });
    await page.emulateMedia({ colorScheme: scheme });
    await signIn();
    const wide = [];
    const silent = [];
    for (const url of await screens(page, client, server)) {
      await page.goto(url);
      await ready(page);
      const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      if (over > 0) wide.push(`${url} +${over}px`);
      silent.push(...(await unnamed(page)).map((html) => `${url}: ${html}`));
    }
    expect(wide).toEqual([]);
    expect(silent).toEqual([]);
  });
}

test("menus and dialogs have names and fit", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 780 });
  const drive = await client.drive({ "a-rather-long-file-name-that-goes-on-and-on-and-on.txt": "x", "docs/": "" });
  await signIn();
  await page.goto(drive.url());
  await link(page, "a-rather-long-file-name-that-goes-on-and-on-and-on.txt").dblclick();
  await page.getByRole("button", { name: "More actions" }).click();
  await expect(page.getByRole("menu")).toBeInViewport({ ratio: 1 });
  expect(await unnamed(page)).toEqual([]);
  await page.getByRole("menuitem", { name: "Move to…" }).click();
  await expect(page.getByRole("dialog")).toBeInViewport({ ratio: 1 });
  expect(await unnamed(page)).toEqual([]);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await page.getByRole("button", { name: "Back", exact: true }).click();
  await expect(link(page, "docs")).toBeVisible();
});

test("Settings lines up with the places above it in a narrow sidebar", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.txt": "a" });
  await page.setViewportSize({ width: 640, height: 780 });
  await signIn();
  await page.goto(drive.url());
  const at = (name) => page.locator(".side .place > :nth-child(2)").filter({ hasText: name }).evaluate((el) => [el.getBoundingClientRect().x, getComputedStyle(el).fontSize]);
  expect(await at("Settings")).toEqual(await at("Trash"));
});
