import { Client, dialog, expect, test, toast } from "./helpers.js";
import { expectStatus } from "./offline.js";

const content = (text) => ({ size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") });
const order = (quantity, finish) => `customer: Alder\nquantity: ${quantity}\npaper: cotton\nfinish: ${finish}\n`;

test.describe("one save of an agent's work", () => {
  let drive, sent, elsewhere;

  // An agent renames an order, then edits its quantity. Others put a new file at the old name and change the finish.
  test.beforeEach(async ({ client, page, signIn }) => {
    drive = await client.drive({ "order.txt": order(400, "matte") });
    const writer = async (label, session) => {
      const { secret } = await client.send("POST", "/v1/tokens", { label, kind: "agent", grants: [{ drive: drive.id, write: true }] });
      const as = new Client({ url: client.url, token: secret });
      return (ops) => as.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops }, { "Bonito-Session": session });
    };
    const [helper, press] = [await writer("Helper", "s1"), await writer("Press", "s2")];
    const first = await drive.stat("order.txt");
    await helper([{ kind: "move", id: first.id, base: first.rev, to: "print-order.txt" }]);
    await helper([{ kind: "put", path: "print-order.txt", base: (await drive.stat("print-order.txt")).rev, content: content(order(1400, "matte")) }]);
    await press([{ kind: "put", path: "order.txt", content: content(order(250, "foil")) }]);
    await drive.write("print-order.txt", order(1400, "foil"));

    [sent, elsewhere] = [[], []];
    page.on("request", (request) => {
      if (new URL(request.url()).origin !== client.url) elsewhere.push(request.url());
      if (request.method() === "POST" && request.url().endsWith("/undo")) sent.push(request.postDataJSON());
    });
    await signIn();
    await page.goto(drive.url("", "activity"));
    await page.getByRole("grid", { name: "Activity" }).getByRole("row").filter({ hasText: "Changed print-order.txt" }).filter({ hasText: "Helper" }).click();
    await expect(page.getByRole("button", { name: /^Undo what Helper did/ })).toHaveText("Undo 1 file and its rename…");
    await page.getByText("Undo a single save", { exact: true }).click();
    await page.getByRole("button", { name: /^Undo only: Changed / }).click();
    await expect(dialog(page).getByRole("list", { name: "Will be put back" }).getByRole("listitem")).toHaveCount(1);
  });

  test.afterEach(() => expect(elsewhere.filter((url) => !/^(data|blob):/.test(url))).toEqual([]));

  const both = async () => ({ paths: await drive.paths(), renamed: await drive.read("print-order.txt"), other: await drive.read("order.txt") });
  const untouched = (renamed) => ({ paths: ["order.txt", "print-order.txt"], renamed, other: order(250, "foil") });

  test("goes back without its rename or what others changed", async ({ page }) => {
    const [id, otherId] = [(await drive.stat("print-order.txt")).id, (await drive.stat("order.txt")).id];
    await expect(dialog(page).getByRole("list", { name: "Will be put back" })).toContainText("print-order.txt");
    await expect(dialog(page).getByRole("list", { name: "Will be left alone" })).toHaveCount(0);
    await dialog(page).getByRole("button", { name: "Undo", exact: true }).click();
    await expect(toast(page, "Undone.")).toBeVisible();
    expect(await both()).toEqual(untouched(order(400, "foil")));
    expect([(await drive.stat("print-order.txt")).id, (await drive.stat("order.txt")).id]).toEqual([id, otherId]);
    const applied = sent.filter((body) => !body.dry_run);
    expect(applied).toHaveLength(1);
    expect(applied[0]).toMatchObject({ session: "s1", seqs: [expect.any(Number)], review: expect.stringMatching(/./) });
    await toast(page, "Undone.").getByRole("button", { name: "Undo" }).click();
    await expect(toast(page, "Brought back.")).toBeVisible();
    expect(await both()).toEqual(untouched(order(1400, "foil")));
  });

  test("stays when the dialog is cancelled", async ({ page }) => {
    await dialog(page).getByRole("button", { name: "Cancel", exact: true }).click();
    await expect(dialog(page)).toHaveCount(0);
    expect(sent.filter((body) => !body.dry_run)).toEqual([]);
    expect(await both()).toEqual(untouched(order(1400, "foil")));
  });

  test("is previewed again when the file changes behind the dialog", async ({ page, client, problems }) => {
    expectStatus(problems, `${client.url}${drive.base}/undo`, 409);
    const undo = dialog(page).getByRole("button", { name: "Undo", exact: true });
    await drive.write("print-order.txt", order(1400, "gloss"));
    await undo.click();
    await expect(dialog(page).getByRole("alert")).toBeVisible();
    await expect(undo).toHaveCount(0);
    expect(await both()).toEqual(untouched(order(1400, "gloss")));
    await dialog(page).getByRole("button", { name: "Refresh preview" }).click();
    await undo.click();
    await expect(toast(page, "Undone.")).toBeVisible();
    expect(await both()).toEqual(untouched(order(400, "gloss")));
    const [stale, applied] = sent.filter((body) => !body.dry_run);
    expect(applied.seqs).toEqual(stale.seqs);
    expect(applied.seqs).toHaveLength(1);
    expect(applied.review).not.toBe(stale.review);
  });
});

test("two edits to the same file have distinct previews even when made together", async ({ client, page, signIn }) => {
  const drive = await client.drive({ "order.txt": order(400, "matte") });
  await drive.write("order.txt", order(1400, "matte"));
  const quantity = await drive.stat("order.txt");
  await drive.write("order.txt", order(1400, "foil"));
  const finish = await drive.stat("order.txt");
  await signIn();
  await page.goto(drive.url("", "activity"));
  await page.getByText("Undo a single save", { exact: true }).click();
  const pick = (entry) => page.getByRole("button", { name: `Undo only: Changed order.txt, commit ${entry.rev}`, exact: true });
  const preview = dialog(page).locator(".diff");
  await pick(finish).click();
  await expect(preview.locator(".del")).toContainText("finish: matte");
  await expect(preview.locator(".add")).toContainText("finish: foil");
  await dialog(page).getByRole("button", { name: "Cancel" }).click();
  await pick(quantity).click();
  await expect(preview.locator(".del")).toContainText("quantity: 400");
  await expect(preview.locator(".add")).toContainText("quantity: 1400");
  await expect(preview).not.toContainText("foil");
  await dialog(page).getByRole("button", { name: "Undo", exact: true }).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(await drive.read("order.txt")).toBe(order(400, "foil"));
});
