import { dialog, expect, link, row, test, toast } from "./helpers.js";

test("a pending preview keeps the selected revision through a move", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes.txt": "First draft", "Work/": "" });
  const { id, rev } = await drive.stat("notes.txt");
  await signIn();

  // The move must finish before the read reaches the server. Keep the selection until the preview renders.
  const moved = Promise.withResolvers();
  const resume = Promise.withResolvers();
  const preview = "**" + drive.base + "/files/notes.txt*";
  await page.route(preview, async (route) => {
    await moved.promise;
    await route.continue();
  }, { times: 1 });
  await page.route("**" + drive.base + "/changes?*", async (route) => {
    await resume.promise;
    await route.continue();
  });

  try {
    await page.goto(drive.url());
    const pending = page.waitForRequest(preview);
    await row(page, "notes.txt").click({ button: "right" });
    const request = await pending;
    await page.getByRole("menuitem", { name: "Move to…" }).click();
    await dialog(page).getByRole("button", { name: "Work", exact: true }).click();
    await dialog(page).getByRole("button", { name: "Move here" }).click();
    await expect(toast(page, "Moved")).toBeVisible();
    await drive.write("Work/notes.txt", "Second draft");
    moved.resolve();

    const response = await request.response();
    expect(response.status()).toBe(206);
    const query = new URL(request.url()).searchParams;
    expect(query.get("rev")).toBe(String(rev));
    expect(query.get("id")).toBe(id);
    await expect(page.getByRole("region", { name: "Source" })).toHaveText("First draft");
  } finally {
    moved.resolve();
    resume.resolve();
  }
  await expect(link(page, "notes.txt")).toHaveCount(0);
  expect(await drive.read("Work/notes.txt")).toBe("Second draft");
});
