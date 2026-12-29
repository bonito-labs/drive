import { Drive, expect, test, toast } from "./helpers.js";
import { disconnect, expectStatus } from "./offline.js";

test.use({ seed: "empty" });

const button = (page, name) => page.getByRole("button", { name, exact: true });
const choose = (page, file) => page.getByRole("checkbox", { name: `Choose ${file}`, exact: true });

async function draftInSleepingTab({ page, client, signIn, problems }, files) {
  const drive = await client.drive(files);
  const { id } = await client.send("POST", `${drive.base}/drafts`, { name: "Travel" });
  const work = new Drive(client, id, "Travel");
  await signIn();
  // A sleeping tab can miss both the discard and its undo.
  for (const source of [drive, work]) {
    await page.route(`${client.url}${source.base}/{events,changes}?after=*`, (route) => disconnect(route, problems));
  }
  return { drive, work };
}

async function reopen(client, work) {
  await client.send("POST", `${work.base}/drop`);
  await client.send("POST", `${work.base}/reopen`);
}

async function markReviewed(page, name) {
  await button(page, "Review tools").click();
  const row = page.getByRole("region", { name, exact: true });
  await button(row, "Mark reviewed").click();
  await expect(button(page, "Reviewed · Undo")).toBeVisible();
}

async function decisions(page) {
  const picked = await page.locator(".choose-one input:checked").evaluateAll((boxes) => boxes.map((box) => box.getAttribute("aria-label")));
  const reviewed = await button(page, "Reviewed · Undo").count();
  const enabled = await page.getByRole("button", { name: /^Accept / }).isEnabled();
  return { picked, reviewed, enabled };
}

const empty = { picked: [], reviewed: 0, enabled: false };

for (const reopened of [true, false]) {
  for (const [side, text] of [["the draft's", "draft"], ["the drive's", "parent"], ["edited copy", "edited"]]) {
    test(`resolve with ${side} ${reopened ? "after reopening" : "while still open"}`, async ({ page, client, signIn, problems }) => {
      const edited = side === "edited copy";
      if (edited) await page.setViewportSize({ width: 640, height: 844 });
      const { drive, work } = await draftInSleepingTab({ page, client, signIn, problems }, { "b.txt": "first\n" });
      for (const file of ["a.txt", "b.txt", "c.txt"]) await work.write(file, "draft\n");
      await drive.write("b.txt", "parent\n");
      const { changed } = await client.send("POST", `${work.base}/update`);
      if (edited) await work.write(changed.find((row) => row.conflict).conflict.path, "edited\n");

      await page.goto(edited ? drive.url("", "needs") : drive.url(work.id, "drafts"));
      const row = page.getByRole("row").filter({ hasText: "Travel" });
      if (edited) await row.click();
      await choose(page, "c.txt").uncheck();
      await markReviewed(page, "New a.txt");
      await expect(button(page, "Accept 1")).toBeEnabled();
      if (reopened) await reopen(client, work);
      await expect(page.getByText("This draft changed.")).toHaveCount(0);
      if (reopened && text === "parent") {
        expectStatus(problems, client.url + work.base + "/accept", 409);
        await button(page, "Accept 1").press("Enter");
        await expect(page.getByText("This draft changed.")).toBeVisible();
        await expect(button(page, "Accept 1")).toBeDisabled();
      }

      const use = button(page, `Use ${side}`);
      if (text === "draft") await use.click();
      else await use.press("Enter");
      await expect(use).toHaveCount(0);
      await expect(button(page, "Discard")).toBeEnabled();
      if (text !== "draft") {
        const name = text === "parent" ? "New c.txt" : "Changed b.txt";
        await expect(page.getByRole("region", { name, exact: true }).locator(".change-toggle")).toBeFocused();
      }
      expect(await work.read("b.txt")).toBe(text + "\n");
      expect(await drive.paths()).toEqual(["b.txt"]);
      expect(await drive.read("b.txt")).toBe("parent\n");
      const picked = text === "parent" ? ["Choose a.txt"] : ["Choose a.txt", "Choose b.txt"];
      expect(await decisions(page)).toEqual(reopened ? empty : { picked, reviewed: 1, enabled: true });
      if (edited) {
        await page.getByRole("link", { name: "Trash", exact: true }).click();
        await page.goBack();
        await row.click();
        await expect(button(page, reopened ? "Accept 0" : "Accept 2")).toBeVisible();
        await expect(choose(page, "c.txt")).not.toBeChecked();
      }
      if (reopened) await choose(page, "c.txt").check();
      const count = reopened ? 1 : picked.length;
      await button(page, `Accept ${count}`).press("Enter");
      await expect(toast(page, count === 1 ? "1 change accepted." : "2 changes accepted.")).toBeVisible();
      expect(await drive.paths()).toEqual(reopened ? ["b.txt", "c.txt"] : ["a.txt", "b.txt"]);
      expect(await drive.read("b.txt")).toBe(reopened ? "parent\n" : text + "\n");
    });
  }

  test(`show the new review ${reopened ? "after reopening" : "while still open"}`, async ({ page, client, signIn, problems }) => {
    const { drive, work } = await draftInSleepingTab({ page, client, signIn, problems }, {});
    for (const file of ["a.txt", "b.txt", "c.txt"]) await work.write(file, "draft\n");
    await page.goto(drive.url(work.id, "drafts"));
    await choose(page, "c.txt").uncheck();
    await markReviewed(page, "New a.txt");
    if (reopened) await reopen(client, work);
    else await work.write("b.txt", "changed\n");

    expectStatus(problems, client.url + work.base + "/accept", 409);
    await button(page, "Accept 2").press("Enter");
    await button(page, "Show the new one").press("Enter");
    await expect(page.getByText("This draft changed.")).toHaveCount(0);
    expect(await decisions(page)).toEqual(reopened ? empty : { picked: ["Choose a.txt"], reviewed: 1, enabled: true });
    expect(await drive.paths()).toEqual([]);
  });

  test(`partial answer ${reopened ? "after reopening" : "while still open"}`, async ({ page, client, signIn, problems }) => {
    const { drive, work } = await draftInSleepingTab({ page, client, signIn, problems }, { "notes/a.txt": "stays\n" });
    const file = await work.stat("notes/a.txt");
    await work.commit([{ kind: "move", id: file.id, base: file.rev, to: "a.txt" }]);
    const notes = await work.stat("notes");
    const { seq } = await client.send("GET", `${work.base}/review`);
    await work.commit([{ kind: "delete", id: notes.id, base: seq }]);
    await work.write("extra.txt", "accepted\n");

    await page.goto(drive.url(work.id, "drafts"));
    await choose(page, "a.txt").uncheck();
    await markReviewed(page, "Moved a.txt");
    // The drive accepts extra.txt but cannot delete notes while a.txt is still there.
    if (reopened) await page.route(client.url + work.base + "/accept", async (route) => {
      const response = await route.fetch();
      await reopen(client, work);
      await route.fulfill({ response });
    }, { times: 1 });
    await button(page, "Accept 2").click();
    await expect(toast(page, "1 change accepted.")).toBeVisible();
    await expect(choose(page, "extra.txt")).toHaveCount(0);
    await expect(button(page, "Discard")).toBeEnabled();
    expect(await drive.paths()).toEqual(["extra.txt", "notes/", "notes/a.txt"]);
    expect(await decisions(page)).toEqual(reopened ? empty : { picked: ["Choose notes"], reviewed: 1, enabled: true });
    await expect(page.getByText("1 change was not accepted.")).toHaveCount(reopened ? 0 : 1);
  });
}
