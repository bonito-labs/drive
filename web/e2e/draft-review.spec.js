import { Client, Drive, expect, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

test("find files beyond the first page and review them without changing what is accepted", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "West/Launch/": "", "East/Launch/": "" });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Codex", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const { id, name } = await bot.send("POST", `${drive.base}/drafts`, { name: "Update launch materials" });
  const work = new Drive(bot, id, name);
  const paths = Array.from({ length: 100 }, (_, i) => `East/Launch/Brief ${i}.md`);
  paths.push("West/Launch/Brief 1.md", "West/Launch/Release.md");
  await work.commit(paths.map((path) => {
    const bytes = Buffer.from(`Updated notes for ${path}\n`);
    return { kind: "put", path, content: { size: bytes.length, inline: bytes.toString("base64") } };
  }));
  await signIn();
  await page.goto(drive.url(id, "drafts"));
  const choose = (path) => page.getByRole("checkbox", { name: `Choose ${path}`, exact: true });
  const button = (name) => page.getByRole("button", { name, exact: true });
  await expect(page.locator(".change")).toHaveCount(100);
  await expect(choose(paths[100])).toHaveCount(0);
  await choose("all").uncheck();
  await choose(paths[0]).check();

  const filter = page.getByRole("searchbox", { name: "Filter by path" });
  await expect(filter).toBeVisible();
  const top = () => page.locator(".review > .detail-body").evaluate((el) => el.getBoundingClientRect().top);
  const before = await top();
  await filter.fill("west/LAUNCH");
  await expect(page.locator(".change")).toHaveCount(2);
  expect(await top(), "typing does not move the files").toBe(before);
  await expect(button("Accept 1")).toBeDisabled();
  await expect(button("Discard")).toBeDisabled();
  await expect(choose("all")).toBeDisabled();
  await expect(choose(paths[100])).not.toBeChecked();
  await filter.press("Enter");
  const first = page.getByRole("region", { name: `New ${paths[100]}` });
  const second = page.getByRole("region", { name: `New ${paths[101]}` });
  await expect(first.locator(".change-toggle")).toBeFocused();
  await expect(first.locator(".line.add")).toContainText(paths[100]);
  await first.getByRole("button", { name: "Mark reviewed" }).press("Enter");
  await expect(second.locator(".change-toggle")).toBeFocused();
  await expect(second.locator(".line.add")).toContainText(paths[101]);
  await expect(choose(paths[101])).not.toBeChecked();

  await filter.press("Enter");
  await expect(second.locator(".change-toggle")).toBeFocused();
  await work.write(paths[100], "Revised brief\n");
  await button("Show the new one").click();
  await expect(first.locator(".line.add")).toContainText("Revised brief");
  await filter.press("Enter");
  await expect(first.locator(".change-toggle")).toBeFocused();
  await expect(first.getByRole("button", { name: "Mark reviewed" })).toBeVisible();

  await filter.fill("missing");
  await expect(page.getByText("No matching changes")).toBeVisible();
  await expect(button("Accept 1")).toBeDisabled();
  await filter.press("Escape");
  await expect(choose(paths[0])).toBeChecked();
  await button("Accept 1").click();
  await expect(toast(page, "1 change accepted.")).toBeVisible();
  expect((await drive.paths()).filter((path) => path.endsWith(".md"))).toEqual([paths[0]]);
});
