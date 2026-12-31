import { expect, link, row, test } from "./helpers.js";

const look = (page) => page.getByRole("dialog", { name: /^Quick look at / });

test("Space shows the same folder sample without loading the rest", async ({ client, signIn, page }) => {
  const entries = Object.fromEntries(Array.from({ length: 1001 }, (_, i) =>
    [`Stations/Plot ${String(i).padStart(4, "0")}.md`, "Surveyed"]));
  const drive = await client.drive(entries);
  await signIn();
  await page.goto(drive.url());
  const requests = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname.endsWith("/entries") && url.searchParams.get("folder") === "Stations") requests.push(url);
  });
  await link(page, "Stations").click();
  const preview = page.locator(".split-detail");
  await expect(preview.getByRole("link")).toHaveCount(200);
  await page.keyboard.press("Space");
  const dialog = look(page);
  await expect(dialog.getByRole("link")).toHaveCount(200);
  await expect(dialog.getByText("First 200 items")).toBeVisible();
  expect(requests.map((url) => url.searchParams.get("limit"))).toEqual(["200"]);
  await drive.write("Stations/Plot 0000.md", "Updated by someone else");
  await expect(dialog.getByRole("listitem").filter({ hasText: "Plot 0000.md" })).toContainText("23 bytes");
  expect(requests).toHaveLength(1);
  const moved = await drive.stat("Stations/Plot 0001.md");
  await drive.commit([{ kind: "move", id: moved.id, base: moved.rev, to: "Archived.md" }]);
  await expect(dialog.getByRole("link", { name: "Plot 0200.md" })).toHaveCount(1);
  await expect(dialog.getByRole("link", { name: "Plot 0001.md" })).toHaveCount(0);
  await expect(dialog.getByRole("link")).toHaveCount(200);
  expect(requests.map((url) => url.searchParams.get("limit"))).toEqual(["200", "200"]);
  await expect(page).toHaveURL(drive.url());
  await dialog.getByRole("button", { name: "Open" }).click();
  await expect(page).toHaveURL(drive.url("Stations"));
  await expect(page.getByRole("grid", { name: "Files" })).toBeVisible();
  await page.keyboard.press("End");
  await expect(link(page, "Plot 1000.md")).toBeInViewport();
});

test("Quick Look follows a folder and opens a child directly", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "North/": "", "South/Journal.md": "# Tides", "Today.txt": "Windy" });
  await signIn();
  await page.goto(drive.url());
  await row(page, "North").click();
  await page.keyboard.press("Space");
  const dialog = look(page);
  await expect(dialog.getByText("This folder is empty")).toBeVisible();
  await drive.write("North/Chart.csv", "High,Low");
  await expect(dialog.getByRole("link", { name: "Chart.csv" })).toBeVisible();
  await page.keyboard.press("ArrowDown");
  await expect(dialog).toHaveAccessibleName("Quick look at South");
  await expect(dialog.getByRole("link")).toHaveText(["Journal.md"]);
  await page.keyboard.press("ArrowDown");
  await expect(dialog.getByText("Windy")).toBeVisible();
  await page.keyboard.press("ArrowUp");
  await dialog.getByRole("link", { name: "Journal.md" }).click();
  await expect(page).toHaveURL(drive.url("South/Journal.md"));
  await expect(page.getByRole("heading", { name: "Tides" })).toBeVisible();
  await page.goBack();
  await expect(row(page, "South")).toHaveAttribute("aria-selected", "true");
  await expect(dialog).toHaveCount(0);
});

test("a preview replaces a deleted child and notices a move out", async ({ client, page, signIn }) => {
  const drive = await client.drive({ "Tides/Morning.txt": "High", "Tides/Night.txt": "Low" });
  await signIn();
  await page.goto(drive.url());
  await link(page, "Tides").click();
  const preview = page.locator(".split-detail");
  await expect(preview.getByRole("link")).toHaveText(["Morning.txt", "Night.txt"]);
  const entry = await drive.stat("Tides/Morning.txt");
  await drive.commit([{ kind: "move", id: entry.id, base: entry.rev, to: "Morning.txt" }]);
  await expect(preview.getByRole("link")).toHaveText(["Night.txt"]);
  const night = await drive.stat("Tides/Night.txt");
  await drive.commit([{ kind: "delete", id: night.id, base: night.rev }]);
  await expect(preview.getByText("This folder is empty")).toBeVisible();
});

test("Quick look keeps its arrows in place from a short folder to a file", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Artwork/One.txt": "1", "Plan.md": "# Plan\n" });
  await page.setViewportSize({ width: 1280, height: 800 });
  await signIn();
  await page.goto(drive.url());
  await row(page, "Artwork").click();
  await page.keyboard.press("Space");
  const dialog = page.getByRole("dialog");
  const next = dialog.getByRole("button", { name: "Next item" });
  await expect(dialog.getByRole("link", { name: "One.txt" })).toBeVisible();
  const [folder, before] = [await dialog.boundingBox(), await next.boundingBox()];
  await page.keyboard.press("ArrowRight");
  await expect(dialog).toHaveAccessibleName("Quick look at Plan.md");
  const [file, after] = [await dialog.boundingBox(), await next.boundingBox()];
  expect(after).toEqual(before);
  expect(folder.height).toBeLessThan(file.height);
});

test("Quick look stays short for a file with little to show", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Empty.txt": "", "Parts.zip": "PK", "Plan.md": "# Plan\n" });
  await page.setViewportSize({ width: 1280, height: 800 });
  await signIn();
  await page.goto(drive.url());
  await row(page, "Empty.txt").click();
  await page.keyboard.press("Space");
  const dialog = look(page);
  for (const [name, height] of [["Empty.txt", 360], ["Parts.zip", 360], ["Plan.md", 736]]) {
    await expect(dialog).toHaveAccessibleName(`Quick look at ${name}`);
    expect((await dialog.boundingBox()).height).toBe(height);
    await page.keyboard.press("ArrowRight");
  }
});
