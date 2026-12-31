import { expect, link, test } from "./helpers.js";

test.use({ seed: "empty" });

async function preferences(page) {
  await page.keyboard.press("Control+,");
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "Preferences" }).click();
  const panel = page.getByRole("main", { name: "Preferences" });
  await expect(panel).toBeVisible();
  return panel;
}

test("one column of values, with a consistent control for each kind of choice", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Order.txt": "400 copies" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "Order.txt")).toBeVisible();
  const panel = await preferences(page);
  const menus = panel.getByRole("combobox");
  const switches = panel.getByRole("switch");
  await expect(menus).toHaveCount(5);
  for (const [i, label] of ["Drive", "Open to", "Look in", "Row spacing", "Sort by"].entries()) {
    await expect(menus.nth(i)).toHaveAccessibleName(label);
  }
  await expect(switches).toHaveCount(3);
  for (const [i, label] of ["Show recent items", "Folders first", "Show preview pane"].entries()) {
    await expect(switches.nth(i)).toHaveAccessibleName(label);
    await expect(switches.nth(i)).toBeChecked();
  }
  for (const width of [1280, 820, 640]) {
    await page.setViewportSize({ width, height: 720 });
    const layout = await panel.locator(".preferences").evaluate((form) => {
      const rect = (el) => el.getBoundingClientRect();
      const fields = [...form.querySelectorAll("select, .column-summary, [role=switch]")];
      const groups = [...form.querySelectorAll("section")].slice(1);
      return {
        headingsAbove: groups.every((s) => {
          const title = rect(s.querySelector("h2")), label = rect(s.querySelector(".drive-option"));
          return title.bottom <= label.top && title.left === label.left;
        }),
        controls: fields.map((el) => [rect(el).left, rect(el).right]),
        overflow: form.scrollWidth - form.clientWidth,
      };
    });
    expect(layout.headingsAbove).toBe(true);
    expect(layout.controls).toHaveLength(9);
    expect(new Set(layout.controls.map(([, right]) => right)).size).toBe(1);
    expect(layout.overflow).toBe(0);
  }
  // A switch's position must communicate its state even without its color.
  const preview = panel.getByRole("switch", { name: "Show preview pane" });
  const knob = () => preview.evaluate((el) => getComputedStyle(el, "::before").translate);
  const on = await knob();
  await preview.press("Space");
  await expect(preview).not.toBeChecked();
  await expect.poll(knob).not.toBe(on);
  await preview.press("Space");
  await expect(preview).toBeChecked();
  await expect.poll(knob).toBe(on);
});

test("Columns stays open for multiple choices and returns focus before Settings closes", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 400 });
  const drive = await client.drive({ "Proof.md": "Page 1" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "Proof.md")).toBeVisible();
  const panel = await preferences(page);
  const summary = panel.locator("summary");
  const list = panel.getByRole("group", { name: "Optional columns" });
  await summary.click();
  await expect(list).toBeInViewport({ ratio: 1 });
  const who = list.getByRole("checkbox", { name: "Changed by" });
  await who.click();
  await expect(who).not.toBeChecked();
  await list.getByText("When", { exact: true }).click();
  await expect(summary).toContainText("Name, Size");
  await list.getByRole("checkbox", { name: "Size" }).press("Escape");
  await expect(list).toBeHidden();
  await expect(summary).toBeFocused();
  await summary.press("Enter");
  await expect(who).not.toBeChecked();
  await who.press("Space");
  await expect(summary).toContainText("Name, Changed by, Size");
  await panel.getByRole("heading", { name: "Preferences" }).click();
  await expect(list).toBeHidden();
  await expect(panel).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(panel).toBeHidden();
  await page.setViewportSize({ width: 1400, height: 820 });
  await expect(page.getByRole("columnheader")).toHaveText(["Name", "Changed by", "Size"]);
});

test("the shared face loads locally and fetches extended Latin only when needed", async ({ page, client, signIn }) => {
  const fonts = new Set();
  page.on("response", (response) => {
    if (response.request().resourceType() === "font" && response.ok()) fonts.add(response.url());
  });
  const drive = await client.drive({ "Report.txt": "Draft" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "Report.txt")).toBeVisible();
  const ready = () => page.evaluate(async () => {
    await document.fonts.ready;
    return document.fonts.check("14px Inter", "Report");
  });
  expect(await ready()).toBe(true);
  const inter = [...fonts].filter((url) => url.includes("/inter/"));
  expect(inter).toEqual([expect.stringMatching(/\/fonts\/inter\/latin\.woff2$/)]);
  const more = await client.drive({ "Łódź 業務.txt": "Draft" });
  await page.goto(more.url());
  await expect(link(page, "Łódź 業務.txt")).toBeVisible();
  expect(await ready()).toBe(true);
  await expect.poll(() => fonts.has(inter[0].replace("latin.woff2", "latin-ext.woff2"))).toBe(true);
  expect([...fonts].every((url) => url.startsWith(client.url + "/assets/"))).toBe(true);
});

test("the sidebar and controls remain legible while the typeface is unavailable", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "Příloha · 業務.txt": "Draft" });
  await page.setViewportSize({ width: 640, height: 400 });
  problems.allow(/\/assets\/(v-\w+\/)?fonts\/inter\/(latin|latin-ext)\.woff2/);
  await page.route("**/assets/**/fonts/inter/*.woff2", (route) => route.fulfill({ status: 404 }));
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "Příloha · 業務.txt")).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
  const access = page.getByRole("navigation", { name: "Drive" }).getByRole("link", { name: "Agents and devices" });
  expect(await access.locator("span").evaluate((el) => el.scrollWidth <= el.clientWidth && el.scrollHeight <= el.clientHeight)).toBe(true);
  const panel = await preferences(page);
  await panel.getByRole("combobox", { name: "Row spacing" }).selectOption("Spacious");
  await panel.getByRole("switch", { name: "Show preview pane" }).click();
  await panel.getByRole("button", { name: "Done" }).click();
  await expect(link(page, "Příloha · 業務.txt")).toBeVisible();
  await expect(page.locator(".split-detail")).toHaveCount(0);
});
