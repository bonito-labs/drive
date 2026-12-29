import { Drive, expect, test } from "./helpers.js";

test.use({ seed: "empty", viewport: { width: 640, height: 844 } });

const row = (page) => page.getByRole("row").filter({ hasText: "Trip" });
const choose = (page, path) => page.getByRole("checkbox", { name: `Choose ${path}`, exact: true });

async function leaveOneOut({ page, client, signIn }) {
  const drive = await client.drive({ "a.txt": "first\n" });
  const { id } = await client.send("POST", `${drive.base}/drafts`, { name: "Trip" });
  const work = new Drive(client, id, "Trip");
  for (const name of ["a.txt", "b.txt", "c.txt"]) await work.write(name, `draft ${name}\n`);
  await signIn();
  await page.goto(drive.url("", "needs"));
  await row(page).click();
  await choose(page, "b.txt").uncheck();
  await page.getByRole("link", { name: "Trash", exact: true }).click();
  await expect(row(page)).not.toBeVisible();
  return { drive, work };
}

test("a choice survives navigation while something unrelated changes on the drive", async ({ page, client, signIn }) => {
  const { drive } = await leaveOneOut({ page, client, signIn });
  await drive.write("unrelated.txt", "x\n");
  await page.goBack();
  await expect(page.getByText("2 of 3 chosen")).toBeVisible();
  await expect(choose(page, "b.txt")).not.toBeChecked();
  await page.getByRole("button", { name: "Accept 2" }).click();
  await expect(page.getByText("2 changes accepted.")).toBeVisible();
  expect(await drive.paths()).toEqual(["a.txt", "c.txt", "unrelated.txt"]);
});

test("a choice survives navigation when nothing changes", async ({ page, client, signIn }) => {
  await leaveOneOut({ page, client, signIn });
  await page.goBack();
  await expect(page.getByText("2 of 3 chosen")).toBeVisible();
});

test("a choice is dropped when what it was about changes", async ({ page, client, signIn }) => {
  const { drive, work } = await leaveOneOut({ page, client, signIn });
  await work.write("c.txt", "revised\n");
  await page.goBack();
  await expect(page.getByText("0 of 3 chosen")).toBeVisible();
  await page.getByRole("link", { name: "Trash", exact: true }).click();
  await drive.write("a.txt", "zero\nfirst\n");
  await page.goBack();
  await expect(page.getByText("0 of 3 chosen")).toBeVisible();
});
