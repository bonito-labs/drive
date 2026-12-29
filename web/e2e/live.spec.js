import { connect, createServer } from "node:net";
import { expect, link, row, test, toggleHistory } from "./helpers.js";

const soon = { timeout: 1000 };

test("another client's changes show on their own", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.txt": "first", "docs/in.txt": "x" });
  // Wide enough for the list to have its Size column.
  await page.setViewportSize({ width: 1600, height: 800 });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "a.txt")).toBeVisible();

  await drive.write("new.txt", "n");
  await expect(link(page, "new.txt")).toBeVisible(soon);
  let entry = await drive.stat("new.txt");
  await drive.commit([{ kind: "move", id: entry.id, base: entry.rev, to: "renamed.txt" }]);
  await expect(link(page, "renamed.txt")).toBeVisible(soon);
  await expect(link(page, "new.txt")).toHaveCount(0);
  await drive.write("renamed.txt", "a much longer text now");
  await expect(row(page, "renamed.txt").locator(".cell-size")).toHaveText("22 bytes", soon);
  entry = await drive.stat("renamed.txt");
  await drive.commit([{ kind: "delete", id: entry.id, base: entry.rev }]);
  await expect(link(page, "renamed.txt")).toHaveCount(0, soon);
});

test("an open file follows edits, renames and deletes", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "docs/a.txt": "first" });
  await signIn();
  await page.goto(drive.url("docs/a.txt"));
  await expect(page.locator(".code")).toHaveText("first\n");
  await drive.write("docs/a.txt", "second");
  await expect(page.locator(".code")).toHaveText("second\n", soon);
  await toggleHistory(page);
  await expect(page.getByRole("complementary", { name: "History" }).getByRole("listitem")).toHaveCount(2);
  let entry = await drive.stat("docs/a.txt");
  await drive.commit([{ kind: "move", id: entry.id, base: entry.rev, to: "docs/b.txt" }]);
  await expect(page).toHaveURL(drive.url("docs/b.txt"), soon);
  await expect(page).toHaveTitle("b.txt - Bonito Drive", soon);
  await expect(page.locator(".code")).toHaveText("second\n");
  entry = await drive.stat("docs/b.txt");
  await drive.commit([{ kind: "delete", id: entry.id, base: entry.rev }]);
  await expect(page.getByRole("heading", { name: "This file is in the trash" })).toBeVisible(soon);
  await page.getByRole("button", { name: "Put it back" }).click();
  await expect(page.locator(".code")).toHaveText("second\n");
});

test("the open folder is renamed, then deleted", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "docs/in.txt": "x" });
  await signIn();
  await page.goto(drive.url("docs"));
  await expect(link(page, "in.txt")).toBeVisible();
  let entry = await drive.stat("docs");
  await drive.commit([{ kind: "move", id: entry.id, base: entry.rev, to: "papers" }]);
  await expect(page).toHaveURL(drive.url("papers"), soon);
  await expect(link(page, "in.txt")).toBeVisible();
  const { seq } = await client.send("GET", drive.base);
  entry = await drive.stat("papers");
  await drive.commit([{ kind: "delete", id: entry.id, base: seq }]);
  await expect(page.getByRole("heading", { name: "Someone moved this folder to the trash" })).toBeVisible(soon);
});

/** Passes connections on to the server until it is cut, as when the server restarts. */
async function proxy(target) {
  const { hostname, port } = new URL(target);
  const open = new Set();
  let down = false;
  const server = createServer((from) => {
    if (down) return from.destroy();
    const to = connect(Number(port), hostname);
    for (const socket of [from, to]) {
      open.add(socket);
      socket.on("error", () => {});
      socket.on("close", () => { open.delete(socket); from.destroy(); to.destroy(); });
    }
    from.pipe(to).pipe(from);
  });
  await new Promise((ok) => server.listen(0, "127.0.0.1", ok));
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    cut: () => { down = true; open.forEach((socket) => socket.destroy()); },
    mend: () => { down = false; },
    close: () => { open.forEach((socket) => socket.destroy()); server.close(); },
  };
}

test("says when the server is gone, and catches up after", async ({ page, client, server, signIn, problems }) => {
  problems.allow(/Failed to load resource|network connection was lost|Could not connect|access control checks|ERR_|EventSource|\/events/);
  const drive = await client.drive({ "a.txt": "a" });
  const through = await proxy(server.url);
  try {
    await signIn(through.url);
    await page.goto(drive.url().replace(server.url, through.url));
    await expect(link(page, "a.txt")).toBeVisible();
    through.cut();
    await expect(page.getByRole("status").filter({ hasText: "Reconnecting" })).toBeVisible();
    await drive.write("meanwhile.txt", "m");
    through.mend();
    await expect(link(page, "meanwhile.txt")).toBeVisible({ timeout: 12_000 });
    await expect(page.getByText("Reconnecting")).toHaveCount(0);
  } finally {
    through.close();
  }
});
