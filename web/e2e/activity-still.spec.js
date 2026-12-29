import { expect, test } from "./helpers.js";

test("the files of a change do not move while the first one is still loading", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.md": "one\n".repeat(3), "b.md": "two" });
  await drive.commit(await Promise.all(["a.md", "b.md"].map(async (path) => {
    const bytes = Buffer.from("new\n".repeat(20));
    return { kind: "put", path, base: (await drive.stat(path)).rev, content: { size: bytes.length, inline: bytes.toString("base64") } };
  })));
  // Keeps the first moments of the page long enough to look at them.
  await page.addInitScript(() => {
    const { setTimeout: later } = window;
    window.setTimeout = (run, wait, ...rest) => later(run, wait === 600 ? 20_000 : wait, ...rest);
  });
  const { id } = await drive.stat("a.md");
  const { promise: held, resolve: release } = Promise.withResolvers();
  await page.route((url) => url.href.includes(id), async (route) => { await held; await route.continue(); });
  await signIn();
  await page.goto(drive.url("", "activity"));
  const section = (name) => page.locator("section.change").filter({ has: page.getByRole("link", { name, exact: true }) });
  try {
    await expect(section("a.md")).toBeVisible();
    await expect(section("b.md")).toHaveCSS("opacity", "0");
  } finally {
    release();
  }
  await expect(section("b.md")).toHaveCSS("opacity", "1");
  await expect(section("a.md").getByText("new").first()).toBeVisible();
});
