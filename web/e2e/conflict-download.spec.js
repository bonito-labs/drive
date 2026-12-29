import { expect, test } from "./helpers.js";

test.use({ seed: "empty" });

const put = (path, bytes) => ({ kind: "put", path, content: { size: bytes.length, inline: bytes.toString("base64") } });
const move = (entry, to) => ({ kind: "move", id: entry.id, base: entry.rev, to });

test("both comparison downloads keep the versions shown when other files take their names", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.bin": "base" });
  const { rev } = await drive.stat("plan.bin");
  const sides = [];
  // Each replacement shares the compared file's revision because they were written together.
  for (const [number, bytes] of [[1, Buffer.from("\0original")], [2, Buffer.from("\0copy")]]) {
    const [result, { entry: replacement }] = (await drive.commit([
      { ...put("plan.bin", bytes), base: rev, on_conflict: "copy" },
      put(`other-${number}.bin`, Buffer.from(`unrelated ${number}`)),
    ])).results;
    expect(result.outcome).toBe(number === 1 ? "applied" : "copied");
    const entry = number === 1 ? result.entry : result.copy;
    expect(entry.rev).toBe(replacement.rev);
    sides.push({ number, entry, replacement, bytes });
  }

  await signIn();
  await page.goto(drive.url("", "conflicts"));
  for (const side of sides) {
    const link = page.getByRole("link", { name: `Download version ${side.number}` });
    await expect(link).toBeVisible();
    side.url = await link.evaluate((a) => a.href);
    expect(new URL(side.url).searchParams.get("rev")).toBe(String(side.entry.rev));
  }

  await drive.commit(sides.flatMap(({ number, entry, replacement }) => [
    move(entry, `moved-${number}.bin`), move(replacement, entry.path),
  ]));
  for (const { number } of sides) await drive.write(`moved-${number}.bin`, "newer content");

  for (const { number, url, entry, bytes } of sides) {
    const response = await page.request.get(url);
    expect(response.status()).toBe(200);
    expect.soft(await response.body(), `Downloaded version ${number}`).toEqual(bytes);
    expect.soft(response.headers()["bonito-id"]).toBe(entry.id);
    expect.soft(response.headers()["bonito-rev"]).toBe(String(entry.rev));
  }
});
