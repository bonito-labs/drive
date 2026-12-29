import { Client, dialog, expect, test, toast } from "./helpers.js";

const east = "Team/East/Plans/bid.md";
const west = "Team/West/Plans/bid.md";
const notes = "Team/West/Plans/notes.md";

async function change(client, drive, label, path) {
  const { secret } = await client.send("POST", "/v1/tokens", { label, kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const agent = new Client({ url: client.url, token: secret });
  const { rev } = await drive.stat(path);
  await agent.send("PUT", `${drive.base}/files/${path}?base=${rev}`, `Edited by ${label}`);
}

for (const [section, action] of [["Activity", "Changed"], ["Working now", "Working on"]]) {
  test(`${section} shows only the folders that distinguish matching file names`, async ({ client, page, signIn }) => {
    const drive = await client.drive({ [east]: "First bid", [west]: "Second bid", [notes]: "Notes" });
    await change(client, drive, "Writer", east);
    await change(client, drive, "Editor", west);
    await change(client, drive, "Reviewer", notes);
    await signIn();
    await page.goto(drive.url("", "activity"));

    const rows = page.getByRole("grid", { name: "Activity" }).getByRole("row").filter({ hasText: action });
    const bids = rows.filter({ hasText: "bid.md" });
    await expect(bids).toHaveCount(2);
    await expect(bids.filter({ hasText: "Writer" })).toContainText("East");
    await expect(bids.filter({ hasText: "Editor" })).toContainText("West");
    await expect(rows.filter({ hasText: /Team|Plans/ })).toHaveCount(0);
    const unique = rows.filter({ hasText: "notes.md" });
    await expect(unique).toBeVisible();
    await expect(unique).not.toContainText("West");

    await bids.filter({ hasText: "East" }).click();
    const detail = page.locator(".split-detail");
    if (action === "Working on") {
      await detail.getByRole("link", { name: east }).click();
      await expect(page).toHaveURL(drive.url(east));
      return;
    }

    const { id, rev } = await drive.stat(east);
    const renamed = "Team/East/Plans/final.md";
    await drive.commit([{ kind: "move", id, base: rev, to: renamed }]);
    await detail.getByRole("link", { name: "bid.md" }).click();
    await expect(page).toHaveURL(`${drive.url(renamed)}?v=${rev}`);
    await page.goBack();
    await bids.filter({ hasText: "West" }).click();
    await detail.getByRole("button", { name: /^Undo/ }).click();
    await expect(dialog(page).getByRole("listitem")).toContainText(west);
    await dialog(page).getByRole("button", { name: "Undo", exact: true }).click();
    await expect(toast(page, "Undone")).toBeVisible();
    expect(await drive.read(west)).toBe("Second bid");
    expect(await drive.read(renamed)).toBe("Edited by Writer");
  });
}

test("a move alone does not create another file, and an actor filter removes ambiguity", async ({ client, page, signIn }) => {
  const old = "Team/East/Plans/cost.md", current = "Team/West/Plans/cost.md";
  const drive = await client.drive({ [east]: "First bid", [west]: "Second bid", [old]: "Original cost" });
  await change(client, drive, "Drafter", old);
  const { id, rev } = await drive.stat(old);
  await drive.commit([{ kind: "move", id, base: rev, to: current }]);
  expect((await drive.stat(current)).id).toBe(id);
  await change(client, drive, "Reviewer", current);
  await change(client, drive, "Writer", east);
  await change(client, drive, "Editor", west);
  await signIn();
  await page.goto(drive.url("", "activity"));
  const rows = page.getByRole("grid", { name: "Activity" }).getByRole("row");
  const moved = rows.filter({ hasText: "cost.md" });
  await expect(moved.filter({ hasText: "Moved" })).toHaveCount(1);
  await expect(moved.filter({ hasText: "Changed" })).toHaveCount(2);
  await expect(moved.filter({ hasText: /East|West/ })).toHaveCount(0);
  const bids = rows.filter({ hasText: "bid.md" });
  async function checkAll() {
    await expect(bids).toHaveCount(4);
    await expect(bids.filter({ hasText: "East" })).toHaveCount(2);
    await expect(bids.filter({ hasText: "West" })).toHaveCount(2);
  }
  await checkAll();
  const filter = page.getByRole("combobox", { name: "Show changes by" });
  const option = filter.getByRole("option").filter({ hasText: "Writer" });
  await filter.selectOption(await option.getAttribute("value"));
  await expect(bids).toHaveCount(2);
  await expect(bids.filter({ hasText: "Writer" })).toHaveCount(2);
  await expect(bids.filter({ hasText: /East|West/ })).toHaveCount(0);
  await filter.selectOption({ label: "Everyone" });
  await checkAll();
});

test("a folder named after the drive is distinct from the top folder", async ({ client, page, signIn }) => {
  const drive = await client.drive();
  const inside = `${drive.name}/index.md`;
  await drive.write("index.md", "Drive index");
  await drive.write(inside, "Folder index");
  await change(client, drive, "Writer", "index.md");
  await change(client, drive, "Editor", inside);
  await signIn();
  await page.setViewportSize({ width: 640, height: 844 });
  await page.goto(drive.url("", "activity"));
  const rows = page.getByRole("grid", { name: "Activity" }).getByRole("row");
  for (const action of ["Changed", "Working on"]) {
    const files = rows.filter({ hasText: `${action} index.md` });
    await expect(files).toHaveCount(2);
    await expect(files.filter({ hasText: "Writer" }).getByText(`${drive.name}/`, { exact: true })).toBeVisible();
    await expect(files.filter({ hasText: "Editor" }).getByText(drive.name, { exact: true })).toBeVisible();
  }
});
