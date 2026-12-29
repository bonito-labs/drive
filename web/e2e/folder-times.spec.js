import { Client, expect, row, test } from "./helpers.js";

test("Files loads nearby folder times and asks for the rest when sorting", async ({ page, client, signIn }) => {
  const files = {};
  for (let i = 0; i < 1120; i++) files[`Project ${i}/`] = "";
  const drive = await client.drive(files);
  const { secret } = await client.send("POST", "/v1/tokens", {
    kind: "agent", label: "Editor", grants: [{ drive: drive.id, folder: "", write: true }],
  });
  const editor = new Client({ url: client.url, token: secret });
  const touch = (i) => editor.send("PUT", `${drive.base}/files/Project%20${i}/note?base=0`, "hello");
  await touch(0);
  await touch(1119);
  await touch(250);
  const middle = await drive.stat("Project 250");
  const asked = [];
  await signIn();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname === `${drive.base}/latest`) asked.push(...url.searchParams.getAll("folder"));
  });
  await page.goto(drive.url());
  await expect(row(page, "Project 0").locator(".actor")).toHaveText("Editor");
  const grid = page.getByRole("grid", { name: "Files" });
  await expect(grid).toHaveAttribute("aria-rowcount", "1121");
  await page.setViewportSize({ width: 640, height: 640 });
  await grid.press("End");
  await expect(row(page, "Project 1119")).toBeVisible();
  await page.setViewportSize({ width: 1280, height: 720 });
  await expect(row(page, "Project 1119").locator(".actor")).toHaveText("Editor");
  await expect(row(page, "Project 1119")).toHaveAttribute("aria-selected", "true");
  expect(asked).not.toContain(middle.id);
  await grid.press("Home");
  await grid.press("Escape");
  await grid.getByRole("button", { name: "Name" }).click();
  await expect(grid.locator(".row[data-index='0']")).toContainText("Project 1119");
  await grid.getByRole("button", { name: "Name" }).click();
  await expect(grid.locator(".row[data-index='0']")).toContainText("Project 0");
  await grid.getByRole("button", { name: "When" }).click();
  await expect(grid.locator(".row[data-index='0']")).toContainText("Project 250");
  await expect.poll(() => asked.length).toBe(1120);
  expect(new Set(asked).size).toBe(1120);
  await drive.write("Project 250/note", "updated");
  await expect(row(page, "Project 250").locator(".actor")).toHaveText("You");
  await grid.getByRole("button", { name: "Changed by" }).click();
  await expect(grid.getByRole("columnheader", { name: "Changed by" })).not.toHaveAttribute("aria-sort", "none");
  await expect.poll(() => asked.length).toBe(1120);
});
