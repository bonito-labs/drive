import { expect, row, test } from "./helpers.js";

// Draw a real picture in the page, so no binary fixture is needed.
const draw = (page, type, width, height) => page.evaluate(async ([type, width, height]) => {
  const canvas = Object.assign(document.createElement("canvas"), { width, height });
  const context = canvas.getContext("2d");
  context.fillStyle = "#c33";
  context.fillRect(0, 0, width, height);
  return canvas.toDataURL(type).split(",")[1];
}, [type, width, height]);

const save = (drive, path, data, base = 0) => drive.commit([{ kind: "put", path, base, content: { size: Buffer.from(data, "base64").length, inline: data } }]);

const loaded = (img) => expect.poll(() => img.evaluate((el) => el.complete && el.naturalWidth)).toBeGreaterThan(0);

test("a folder of pictures shows small copies in the list and beside it", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Trip/notes.txt": "Low tide", "Trip/map.svg": '<svg xmlns="http://www.w3.org/2000/svg" width="40" height="30"><rect width="40" height="30" fill="#36c"/></svg>' });
  await signIn();
  await save(drive, "Trip/shore.jpg", await draw(page, "image/jpeg", 1600, 900));
  await save(drive, "Trip/reeds.png", await draw(page, "image/png", 900, 1600));
  const originals = [];
  page.on("request", (request) => { if (/\/files\/.*\.(jpg|png)/.test(request.url())) originals.push(request.url()); });

  await page.goto(drive.url("Trip"));
  const shore = row(page, "shore.jpg").locator(".thumbnail img");
  await loaded(shore);
  expect(await shore.evaluate((img) => [img.naturalWidth, img.naturalHeight])).toEqual([320, 180]);
  await loaded(row(page, "map.svg").locator(".thumbnail img"));
  await expect(row(page, "notes.txt").locator('svg.icon[data-kind="text"]')).toBeVisible();
  const starts = await Promise.all(["shore.jpg", "notes.txt"].map((name) => row(page, name).locator(".name").evaluate((el) => el.getBoundingClientRect().left)));
  expect(starts[0]).toBe(starts[1]);

  const album = page.getByRole("region", { name: "Pictures" });
  await expect(album.getByRole("link")).toHaveText(["map.svg", "reeds.png", "shore.jpg"]);
  await loaded(album.getByRole("link", { name: "reeds.png" }).locator("img"));
  expect(originals).toEqual([]);

  await page.goto(drive.url());
  await row(page, "Trip").click();
  const peek = page.locator(".album");
  await expect(peek.getByRole("link")).toHaveCount(4);
  await peek.getByRole("link", { name: "shore.jpg" }).click();
  await expect(page).toHaveURL(new RegExp("Trip/shore\\.jpg"));
  await page.goBack();
  await expect(row(page, "Trip")).toBeVisible();
});

test("a new version changes the thumbnail and a broken picture keeps its icon", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "broken.png": "not a picture", "notes.txt": "a", "more.txt": "b" });
  await signIn();
  await save(drive, "cover.png", await draw(page, "image/png", 640, 320));
  await page.goto(drive.url());
  const cover = row(page, "cover.png").locator(".thumbnail img");
  await loaded(cover);
  await expect(row(page, "broken.png").locator('svg.icon[data-kind="image"]')).toBeVisible();

  const { rev } = await drive.stat("cover.png");
  await save(drive, "cover.png", await draw(page, "image/png", 320, 640), rev);
  await expect.poll(() => cover.evaluate((img) => [img.naturalWidth, img.naturalHeight])).toEqual([160, 320]);
});

test("a folder with a few pictures among other files keeps its recent changes", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.svg": "<svg xmlns='http://www.w3.org/2000/svg'/>", "b.svg": "<svg xmlns='http://www.w3.org/2000/svg' width='1'/>", "c.txt": "c", "d.txt": "d", "e.txt": "e" });
  await signIn();
  await page.goto(drive.url());
  await expect(page.getByRole("heading", { name: "Recently changed" })).toBeVisible();
  await expect(page.locator(".album")).toHaveCount(0);
});
