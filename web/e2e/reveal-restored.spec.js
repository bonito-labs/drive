import { expect, test, toast } from "./helpers.js";

const bin = (page) => page.getByRole("grid", { name: "Deleted files and folders" });
const selected = (page) => page.getByRole("grid", { name: "Files", exact: true }).getByRole("row", { selected: true });
const reveal = (notice) => notice.getByRole("button", { name: "Show in folder", exact: true });

async function remove(drive, path) {
  const { kind, id, rev } = await drive.stat(path);
  const base = kind === "folder" ? (await drive.client.send("GET", drive.base)).seq : rev;
  await drive.commit([{ kind: "delete", id, base, path }]);
  return id;
}

async function putBack(page, drive, name) {
  await page.goto(drive.url("", "trash"));
  await bin(page).getByRole("row").filter({ hasText: name }).click();
  await page.getByRole("button", { name: "Put back", exact: true }).click();
  const notice = toast(page, "Put back ");
  await expect(notice).toBeVisible();
  return notice;
}

test("show the renamed copy after restoring it, then Undo from Files", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits/);
  const drive = await client.drive({ "Proofs/Cover.txt": "gold foil", "Proofs/inside.txt": "paper" });
  const id = await remove(drive, "Proofs/Cover.txt");
  await drive.write("Proofs/Cover.txt", "colleague");
  await signIn();
  const checks = [];
  page.on("request", (request) => {
    if (request.url().endsWith(`/stat?id=${id}`)) checks.push(request.method());
  });
  const notice = await putBack(page, drive, "Cover.txt");
  await expect(notice).toContainText("Put back Cover 2.txt. The old name was taken.");
  expect(checks).toEqual([]);
  const before = (await client.send("GET", drive.base)).seq;
  await reveal(notice).press("Enter");
  await expect(page).toHaveURL(drive.url("Proofs"));
  await expect(selected(page)).toContainText("Cover 2.txt");
  await expect(page.locator(".file-body .code")).toHaveText("gold foil");
  expect(checks).toEqual(["GET"]);
  expect((await client.send("GET", drive.base)).seq).toBe(before);
  expect((await drive.stat("Proofs/Cover 2.txt")).id).toBe(id);
  await expect(reveal(notice)).toHaveCount(0);
  await notice.getByRole("button", { name: "Undo" }).click();
  await expect(selected(page)).toHaveCount(0);
  await expect.poll(() => drive.paths()).toEqual(["Proofs/", "Proofs/Cover.txt", "Proofs/inside.txt"]);
  expect(await drive.read("Proofs/Cover.txt")).toBe("colleague");
});

test("the restore notice follows an item moved again while the name is reused", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "proof.txt": "original" });
  const id = await remove(drive, "proof.txt");
  await signIn();
  const notice = await putBack(page, drive, "proof.txt");
  const file = await drive.stat("proof.txt");
  await drive.commit([{ kind: "move", id, base: file.rev, to: "Sent/Approved.txt" }]);
  await drive.write("proof.txt", "replacement");
  await reveal(notice).click();
  await expect(page).toHaveURL(drive.url("Sent"));
  await expect(selected(page)).toContainText("Approved.txt");
  await expect(page.locator(".file-body .code")).toHaveText("original");
  expect(await drive.read("proof.txt")).toBe("replacement");
  await page.goBack();
  await expect(page).toHaveURL(drive.url("", "trash"));
});

test("a folder is revealed at the drive root in a small desktop window", async ({ page, client, signIn }) => {
  const name = "Proofs and notes " + "m".repeat(178);
  const drive = await client.drive({ [name + "/letter.txt"]: "letter" });
  await remove(drive, name);
  await signIn();
  await page.setViewportSize({ width: 640, height: 400 });
  const notice = await putBack(page, drive, "Proofs and notes");
  await expect(reveal(notice)).toBeInViewport({ ratio: 1 });
  await expect(notice.getByRole("button", { name: "Undo" })).toBeInViewport({ ratio: 1 });
  await reveal(notice).click();
  await expect(page).toHaveURL(drive.url());
  await expect(selected(page)).toContainText(name);
  await expect(page.locator(".split-detail").getByRole("link", { name: "letter.txt" })).toBeVisible();
});

test("a second deletion leaves a replacement alone", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "file.txt": "initial" });
  const id = await remove(drive, "file.txt");
  await signIn();
  const notice = await putBack(page, drive, "file.txt");
  expect(await remove(drive, "file.txt")).toBe(id);
  await drive.write("file.txt", "replacement");
  problems.allow(new RegExp("status of 404 .*/stat[?]id=" + id));
  await reveal(notice).click();
  await expect(toast(page, "This item is no longer available.")).toBeVisible();
  await expect(page).toHaveURL(drive.url("", "trash"));
  expect(await drive.read("file.txt")).toBe("replacement");
});

test("a late location lookup cannot take over a new view", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Proofs/order.txt": "sample" });
  const id = await remove(drive, "Proofs/order.txt");
  await signIn();
  const notice = await putBack(page, drive, "order.txt");
  const pending = Promise.withResolvers();
  await page.route("**/stat?id=" + id, (route) => pending.resolve(route), { times: 1 });
  await reveal(notice).click();
  const route = await pending.promise;
  await page.getByRole("link", { name: "Activity", exact: true }).click();
  await expect(reveal(notice)).toHaveCount(0);
  await route.fulfill({ json: await drive.stat("Proofs/order.txt") });
  await expect(page.getByRole("grid", { name: "Activity", exact: true })).toContainText("order.txt");
  await expect(page).toHaveURL(drive.url("", "activity"));
});

test("putting back a batch never guesses which item to show", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.txt": "one", "b.txt": "two" });
  for (const name of ["a.txt", "b.txt"]) await remove(drive, name);
  await signIn();
  await page.goto(drive.url("", "trash"));
  await bin(page).getByRole("row").filter({ hasText: "a.txt" }).click();
  await bin(page).getByRole("row").filter({ hasText: "b.txt" }).click({ modifiers: ["Shift"] });
  await page.getByRole("button", { name: "Put back", exact: true }).click();
  const notice = toast(page, "Put back 2 items.");
  await expect(notice).toBeVisible();
  await expect(reveal(notice)).toHaveCount(0);
  await expect(notice.getByRole("button", { name: "Undo" })).toBeVisible();
});
