import { expect, test } from "./helpers.js";

const comparison = (page) => page.locator(".activity-detail .change-body");

async function prepare(client, remove, historical) {
  const drive = await client.drive({ "print.txt": "first proof\n" });
  const { id, rev } = await drive.stat("print.txt");
  await drive.write("print.txt", "final proof\n");
  const latest = await drive.stat("print.txt");
  const deletion = remove ? await drive.commit([{ kind: "delete", id, base: latest.rev }]) : null;
  const restore = { kind: "restore", id, base: deletion?.seq ?? latest.rev };
  if (historical) restore.restore_rev = rev;
  if (remove) {
    await drive.write("print.txt", "another file\n");
    restore.to = "restored.txt";
  }
  const { seq } = await client.send("POST", drive.base + "/commits", {
    key: crypto.randomUUID(), ops: [restore],
  }, { "Bonito-Session": "proofing" });
  const activity = drive.url("", "activity") + "?session=proofing";
  return { drive, id, latest, deletion, seq, activity };
}

for (const kind of ["from Trash", "older version from Trash", "earlier live version"]) {
  test(`compare a restored file with its own previous text • ${kind}`, async ({ page, signIn, client }) => {
    const remove = kind.includes("Trash");
    const historical = kind !== "from Trash";
    const { drive, id, latest, deletion, seq, activity } = await prepare(client, remove, historical);
    const manifests = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname === drive.base + "/manifest") manifests.push([url.searchParams.get("id"), Number(url.searchParams.get("rev"))]);
    });
    await signIn();
    await page.goto(activity);
    const detail = comparison(page);
    if (historical) {
      await expect(detail.locator(".line.del")).toContainText("final proof");
      await expect(detail.locator(".line.add")).toContainText("first proof");
    } else {
      await expect(detail).toContainText("The text matches the version before deletion.");
    }
    if (remove && historical) await expect(detail).toContainText("Compared with the version before deletion.");
    if (!remove) await expect(detail).not.toContainText("deletion");
    await expect(detail).not.toContainText("another file");
    expect(manifests).not.toContainEqual([id, deletion?.seq]);
    expect(manifests.sort()).toEqual([[id, latest.rev], [id, seq]].sort());
    await page.goto(activity + "&view=files");
    await expect(comparison(page)).toContainText(historical ? "final proof" : "The text matches the version before deletion.");
    await expect(page.locator(".field-error")).toHaveCount(0);
  });
}

test("a compound deletion can fill the first history page", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "draft.txt": "old\n" });
  const { id, rev } = await drive.stat("draft.txt");
  const deletion = await drive.commit([
    { kind: "put", id, base: rev, content: { size: 4, inline: Buffer.from("new\n").toString("base64") } },
    { kind: "delete", id, base: rev },
  ]);
  await client.send("POST", drive.base + "/commits", {
    key: crypto.randomUUID(), ops: [{ kind: "restore", id, base: deletion.seq }],
  }, { "Bonito-Session": "rescue" });
  const pages = [];
  await signIn();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname.endsWith("/history") && url.searchParams.get("id") === id) {
      pages.push(Number(url.searchParams.get("before")));
    }
  });
  await page.goto(drive.url("", "activity") + "?session=rescue");
  await expect(comparison(page).locator(".line.del")).toContainText("old");
  await expect(comparison(page).locator(".line.add")).toContainText("new");
  expect(pages).toEqual([deletion.seq + 1, deletion.seq]);
});

test("a gap in visible history never turns a namesake or a different revision into the baseline", async ({ page, signIn, client }) => {
  const { drive, id, deletion, activity } = await prepare(client, true, true);
  const named = await drive.stat("print.txt");
  await signIn();
  const reads = [];
  await page.route("**/history?*", async (route) => {
    const { searchParams } = new URL(route.request().url());
    if (searchParams.get("id") !== id) return route.continue();
    const { changes } = await client.send("GET", drive.base + "/history?id=" + id + "&before=" + (deletion.seq + 1));
    await route.fulfill({ json: { changes: [changes[0], { ...changes[1], entry: { ...changes[1].entry, id: named.id } }] } });
  });
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname.endsWith("/manifest")) reads.push([url.searchParams.get("id"), Number(url.searchParams.get("rev"))]);
  });
  await page.goto(activity);
  await expect(comparison(page)).toContainText("The previous version is unavailable.");
  await expect(comparison(page).locator(".diff")).toHaveCount(0);
  expect(reads.every(([found, rev]) => found === id && rev > deletion.seq)).toBe(true);
});

test("an ordinary edit still reads only its own two versions", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "print.txt": "first proof\n" });
  const { id, rev } = await drive.stat("print.txt");
  await client.send("PUT", drive.base + "/files/print.txt?base=" + rev, "final proof\n", { "Bonito-Session": "finishing" });
  await signIn();
  const reads = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.searchParams.get("id") === id) reads.push(url.pathname.split("/").at(-1));
  });
  await page.goto(drive.url("", "activity") + "?session=finishing");
  await expect(comparison(page).locator(".line.add")).toContainText("final proof");
  await expect(comparison(page).locator(".line.del")).toContainText("first proof");
  expect(reads).toEqual(["manifest", "manifest"]);
});
