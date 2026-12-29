import { Client, expect, test } from "./helpers.js";

test.use({ seed: "empty" });

async function pair(page, client, signIn) {
  const drive = await client.drive({ "order.txt": "Quantity 1400\n" });
  const first = await drive.stat("order.txt");
  await drive.commit([{ kind: "move", id: first.id, base: first.rev, to: "print-order.txt" }]);
  await drive.write("order.txt", "Quantity 400\n");
  const moved = await drive.stat("print-order.txt");
  const other = await drive.stat("order.txt");
  await signIn();
  await page.addInitScript(() => {
    window.answers = [];
    window.webkit = { messageHandlers: { bonito: { postMessage(message) {
      if (message.reviewed) window.answers.push(message.reviewed);
    } } } };
  });
  const url = drive.url(`separate/${moved.id}/${other.id}`, "needs");
  return { drive, moved, other, url };
}

const answers = (page) => page.evaluate(() => window.answers);
const button = (page, name) => page.getByRole("button", { name, exact: true });

test("separate saves can wait, and keeping both acknowledges only the files just compared", async ({ page, client, signIn }) => {
  const { drive, moved, other, url } = await pair(page, client, signIn);
  await page.goto(url);
  await expect(page.locator(".diff .line.del .src")).toHaveText("Quantity 1400");
  await expect(page.locator(".diff .line.add .src")).toHaveText("Quantity 400");
  await expect(page.getByRole("group", { name: "Which to keep" })).toHaveCount(0);
  await button(page, "Cancel").click();
  await expect(page).toHaveURL(drive.url("", "needs"));
  expect(await answers(page)).toEqual([]);
  await page.reload();
  await page.getByRole("row").filter({ hasText: "saved separately" }).click();
  await expect(button(page, "Keep both files")).toBeEnabled();

  const { entry } = await drive.write(other.path, "Quantity 500\n");
  await expect(button(page, "Compare again")).toBeVisible();
  await expect(button(page, "Keep both files")).toHaveCount(0);
  expect(await answers(page)).toEqual([]);
  await button(page, "Compare again").click();
  await expect(page.locator(".diff .line.add .src")).toHaveText("Quantity 500");
  const { seq } = await client.send("GET", drive.base);
  await button(page, "Keep both files").click();
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  expect(await answers(page)).toEqual([{ drive: drive.id, moved_id: moved.id, id: other.id, moved_rev: moved.rev, rev: entry.rev }]);
  expect((await client.send("GET", drive.base)).seq).toBe(seq);
  expect(await drive.read(moved.path)).toBe("Quantity 1400\n");
  expect(await drive.read(other.path)).toBe("Quantity 500\n");
});

test("the missing side of a separate save uses the drive revision before the final file checks", async ({ page, client, signIn, problems }) => {
  const { drive, moved, other, url } = await pair(page, client, signIn);
  await drive.commit([{ kind: "delete", id: moved.id, path: moved.path, base: moved.rev }]);
  problems.allow(/status of 404 .*\/stat\?id=/);
  await page.goto(url);
  await expect(page.getByText(/Only one file is available/)).toBeVisible();
  await drive.write(moved.path, "Different file\n");
  const { seq } = await client.send("GET", drive.base);
  const reads = [];
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (pathname === drive.base || pathname === drive.base + "/stat") reads.push(pathname);
  });
  await button(page, "Dismiss reminder").click();
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  expect(reads.slice(0, 3)).toEqual([drive.base, drive.base + "/stat", drive.base + "/stat"]);
  expect(await answers(page)).toEqual([{ drive: drive.id, moved_id: moved.id, id: other.id, moved_rev: seq, rev: other.rev }]);
  expect((await client.send("GET", drive.base)).seq).toBe(seq);
});

test("a link from a separate save follows that file and revision when its name is reused", async ({ page, client, signIn }) => {
  const { drive, moved, url } = await pair(page, client, signIn);
  await page.goto(url);
  const link = page.getByRole("link", { name: moved.path, exact: true });
  await expect(link).toBeVisible();
  const saved = new URL(await link.getAttribute("href"), url);
  await drive.commit([{ kind: "move", id: moved.id, base: moved.rev, to: "final.txt" }]);
  await drive.write("final.txt", "Quantity 1600\n");
  await drive.write(moved.path, "Different file\n");
  await page.goto(saved.href);
  await expect(page).toHaveURL(`${drive.url("final.txt")}?v=${moved.rev}&id=${moved.id}`);
  await expect(page.locator(".file-body .code")).toHaveText("Quantity 1400");
  await expect(page.getByRole("button", { name: "Edit", exact: true })).toHaveCount(0);
});

test("a missing pair can wait alongside a held session in wide and narrow windows", async ({ page, client, signIn, problems }) => {
  const { drive, moved, other, url } = await pair(page, client, signIn);
  await drive.commit([moved, other].map(({ id, path, rev }) => ({ kind: "delete", id, path, base: rev })));
  problems.allow(/status of 404 .*\/stat\?id=/);
  const { rev } = await client.send("GET", `${drive.base}/rules`);
  await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "ask-first" }] });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const writer = new Client({ url: client.url, token: secret });
  await expect(writer.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), session: "job-west", ops: [{ kind: "mkdir", path: "report" }],
  })).rejects.toThrow(/held/);
  const { holds: [hold] } = await client.send("GET", `${drive.base}/holds`);

  await page.goto(url);
  await expect(page.getByText(/Neither file is available/)).toBeVisible();
  await button(page, "Cancel").click();
  const queue = page.getByRole("grid", { name: "Needs you" });
  const job = queue.getByRole("row", { name: /job-west/ });
  for (const width of [1280, 640]) {
    await page.setViewportSize({ width, height: 720 });
    await expect(job).toContainText("Writer");
    await expect(queue.getByRole("row", { name: /Two files/ })).toHaveText(/Two files\s*saved separately/);
  }
  await queue.getByRole("row", { name: /Two files/ }).click();
  await expect(page.getByText(/Neither file is available/)).toBeVisible();
  await job.click();
  await expect(page).toHaveURL(drive.url(`hold/${hold.id}`, "needs"));
  await expect(page.locator(".needs-detail")).toContainText("job-west");
  expect(await answers(page)).toEqual([]);
});
