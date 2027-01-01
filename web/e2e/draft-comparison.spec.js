import { Drive, dialog, expect, test } from "./helpers.js";

test("compare a single edit with another draft before opening its review", async ({ client, page, signIn }) => {
  const drive = await client.drive({ "pricing.md": "Original\n" });
  async function propose(name, proposal) {
    const { id } = await client.send("POST", `${drive.base}/drafts`, { name });
    const work = new Drive(client, id, name);
    await work.write("pricing.md", proposal);
    return work;
  }
  const first = await propose("Simple", "Basic\n");
  const second = await propose("Detailed", "Premium\n");
  await second.write("notes.md", "Second draft only\n");
  await signIn();
  await page.goto(drive.url(`draft/${first.id}`, "needs"));
  await page.getByRole("button", { name: "Compare drafts" }).click();
  const box = dialog(page);
  const side = (name) => box.getByRole("region", { name, exact: true });
  await expect(side("Simple")).toContainText("Basic");
  await expect(side("Detailed")).toContainText("Premium");
  await expect(box.getByRole("button", { name: /Accept|Discard/ })).toHaveCount(0);
  await box.getByRole("combobox", { name: "File" }).selectOption({ index: 1 });
  await expect(side("Simple")).toContainText("No matching change");
  await expect(side("Detailed")).toContainText("Second draft only");
  await second.write("notes.md", "Revised notes\n");
  await first.write("pricing.md", "New basic\n");
  await box.getByRole("button", { name: "Refresh" }).click();
  await expect(side("Detailed")).toContainText("Revised notes");
  await box.getByRole("combobox", { name: "File" }).selectOption({ index: 0 });
  await expect(side("Simple")).toContainText("New basic");
  await box.getByRole("button", { name: "Review Simple" }).click();
  await expect(page.getByRole("region", { name: "Review of Simple" })).toContainText("New basic");
  await page.getByRole("button", { name: "Compare drafts" }).click();
  await page.setViewportSize({ width: 390, height: 700 });
  expect(await box.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await box.getByRole("button", { name: "Review Detailed" }).click();
  await expect(page.getByRole("region", { name: "Review of Detailed" })).toBeVisible();
  expect(await drive.read("pricing.md")).toBe("Original\n");
  expect(await drive.paths()).toEqual(["pricing.md"]);
});
