import { encodePath, expect, forgive, link, test } from "./helpers.js";

test.use({ seed: "empty" });

async function openConflict(page, client, problems, name) {
  const drive = await client.drive({ "plan.md": "Meet on Monday.\n" });
  const { url } = await client.send("POST", `${drive.base}/invites`, { role: "editor" });
  await page.goto(url);
  await page.getByLabel("Your name").fill(name);
  await page.getByRole("button", { name: "Join", exact: true }).click();
  await expect(link(page, "plan.md")).toBeVisible();
  forgive(problems);
  const { rev } = await drive.stat("plan.md");
  await page.goto(drive.url("plan.md"));
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await page.getByRole("textbox", { name: /^Text of / }).fill("Meet on Tuesday.\n");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByRole("status").filter({ hasText: /^Saved$/ })).toBeVisible();
  await page.getByRole("button", { name: "Done", exact: true }).click();
  const { outcome, copy } = await client.send("PUT", `${drive.base}/files/plan.md?base=${rev}&on_conflict=copy`, "Meet on Wednesday.\n");
  expect(outcome).toBe("copied");

  await page.goto(drive.url("", "conflicts"));
  const detail = page.locator(".split-detail");
  await expect(detail.locator(".line.add .src")).toHaveText("Meet on Wednesday.");
  return { drive, copy, detail };
}

test("inspect each person's version and return to the comparison without saving", async ({ page, client, problems }) => {
  const { drive, copy, detail } = await openConflict(page, client, problems, "Rosa Vega");
  const versions = detail.getByRole("listitem");
  await expect(versions.filter({ hasText: "Version 1" })).toContainText("You");
  await expect(versions.filter({ hasText: "Version 2" })).toContainText("Ana Ruiz");
  const views = detail.getByRole("group", { name: "View versions" });
  const selected = views.getByRole("button", { pressed: true });
  await expect(selected).toHaveAccessibleName("Compare");
  for (const [name, text] of [["Version 1", "Meet on Tuesday."], ["Version 2", "Meet on Wednesday."]]) {
    await views.getByRole("button", { name, exact: true }).click();
    await expect(selected).toHaveAccessibleName(name);
    await expect(detail.getByRole("region", { name: "Source" })).toHaveText(text);
    await expect(detail.locator(".diff")).toHaveCount(0);
  }
  await views.getByRole("button", { name: "Compare", exact: true }).click();
  await expect(selected).toHaveAccessibleName("Compare");
  await expect(detail.locator(".line.del .src")).toHaveText("Meet on Tuesday.");
  await expect(detail.locator(".line.add .src")).toHaveText("Meet on Wednesday.");
  expect((await client.send("GET", drive.base)).seq).toBe(copy.rev);
});

for (const [side, editor, first, second, outdated] of [
  ["original", "Lena Woods", "Friday", "Wednesday", "Tuesday"],
  ["copy", "Ira Webb", "Tuesday", "Friday", "Wednesday"],
]) {
  test(`a new edit to the ${side} needs a fresh comparison before choosing`, async ({ page, client, problems }) => {
    const { drive, copy, detail } = await openConflict(page, client, problems, editor);
    const choices = detail.getByRole("group", { name: "Which to keep" });
    await expect(choices).toBeVisible();
    const { entry } = await drive.write(side === "original" ? "plan.md" : copy.path, "Meet on Friday.\n");
    await expect(detail.getByText(/changed while you were looking/)).toBeVisible();
    await expect(choices).toHaveCount(0);
    await detail.getByRole("button", { name: "Compare again" }).click();
    await expect(detail.locator(".line.del .src")).toHaveText(`Meet on ${first}.`);
    await expect(detail.locator(".line.add .src")).toHaveText(`Meet on ${second}.`);
    await expect(detail).not.toContainText(outdated);
    await expect(choices).toBeVisible();
    expect((await client.send("GET", drive.base)).seq).toBe(entry.rev);
  });
}

test("matching starts do not hide different endings beyond the comparison limit", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const start = "a".repeat((512 << 10) - 1) + "\n";
  const { entry: base } = await drive.write("report.txt", start + "Monday\n");
  const { entry } = await drive.write("report.txt", start + "Tuesday\n");
  const { outcome, copy } = await client.send("PUT", `${drive.base}/files/report.txt?base=${base.rev}&on_conflict=copy`, start + "Wednesday\n");
  expect(outcome).toBe("copied");
  await signIn();
  await page.goto(drive.url("", "conflicts"));
  const detail = page.locator(".split-detail");
  await expect(detail).toContainText("Only the start of each file is compared.");
  await expect(detail).not.toContainText("The text is the same");
  for (const [number, version] of [[1, entry], [2, copy]]) {
    const download = detail.getByRole("link", { name: `Download version ${number}` });
    await expect(download).toHaveAttribute("href", `${drive.base}/files/${encodePath(version.path)}?rev=${version.rev}&download=1&id=${version.id}`);
  }
});
