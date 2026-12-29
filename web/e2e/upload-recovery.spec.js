import { dialog, expect, link, test } from "./helpers.js";

async function upload(page, files) {
  await page.getByRole("button", { name: "New", exact: true }).click();
  const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
  await chooser.setFiles(Object.entries(files).map(([name, text]) => ({ name, mimeType: "text/plain", buffer: Buffer.from(text) })));
  return page.getByRole("region", { name: "Uploads" });
}

test("a stopped upload can still be continued after the success notice would close", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "first.txt": "first" });
  await page.clock.install();
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "first.txt")).toBeVisible();

  const text = "x".repeat(100_000);
  const { promise, resolve } = Promise.withResolvers();
  await page.route("**/blocks/missing", async (route) => {
    await promise;
    await route.continue();
  });
  const panel = await upload(page, { "report.txt": text });
  try {
    await panel.getByRole("button", { name: "Stop" }).click();
    await expect(panel).toContainText("Stopped");
  } finally {
    resolve();
  }
  await page.clock.runFor(150);
  await page.clock.fastForward(10_000);
  await panel.getByRole("button", { name: "Continue" }).click({ timeout: 5000 });
  await expect(panel).toContainText("Done");
  expect(await drive.read("report.txt")).toBe(text);
  await page.clock.runFor(150);
  await page.clock.fastForward(10_000);
  await expect(panel).toBeHidden();
});

test("retrying only the failed file preserves later edits to the one that arrived", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes/": "" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "notes")).toBeVisible();

  const panel = await upload(page, { "report.txt": "first", notes: "local notes" });
  await dialog(page).getByRole("button", { name: "Replace" }).click();
  await expect(panel).toContainText("1 file did not arrive");
  await expect(panel).toContainText("notes: A folder with this name is already there.");
  expect(await drive.read("report.txt")).toBe("first");
  await drive.write("report.txt", "later edit");
  const { rev } = await drive.stat("report.txt");

  await panel.getByRole("button", { name: "Try again" }).click();
  await dialog(page).getByRole("button", { name: "Keep both" }).click();
  await expect(panel).toContainText("Done");
  expect(await drive.paths()).toEqual(["notes 2", "notes/", "report.txt"]);
  expect(await drive.read("notes 2")).toBe("local notes");
  expect(await drive.read("report.txt")).toBe("later edit");
  expect((await drive.stat("report.txt")).rev).toBe(rev);
});
