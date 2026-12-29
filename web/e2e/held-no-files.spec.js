import { Client, expect, test, toast } from "./helpers.js";

const content = { size: 6, inline: Buffer.from("before").toString("base64") };

/** A delete of notes waits, and before anyone answers the owner removes what is at path. */
async function emptied(page, client, signIn, path) {
  const drive = await client.drive({ "outside.txt": "before", "notes/empty/": "" });
  await drive.commit(Array.from({ length: 5 }, (_, i) => ({ kind: "put", path: `old/${i}.md`, content }))
    .concat({ kind: "put", path: "notes/memo.md", content }));
  const { seq } = await client.send("GET", drive.base);
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const remove = (target) => bot.send("POST", `${drive.base}/commits`,
    { key: crypto.randomUUID(), deletes: "hold", ops: [{ kind: "delete", path: target, base: seq }] });
  await remove("old");
  await expect(remove("notes")).rejects.toThrow(/held/);
  const { rev } = await drive.stat(path);
  await drive.commit([{ kind: "delete", path, base: path === "notes" ? seq : rev }]);
  await signIn();
  await page.goto(drive.url("", "needs"));
  return drive;
}

const title = (page) => page.locator(".needs-detail h2");

test("a delete that takes only folders says so on its title and buttons", async ({ page, client, signIn }) => {
  const drive = await emptied(page, client, signIn, "notes/memo.md");
  await expect(title(page)).toHaveText("Delete the folder");
  await expect(page.getByRole("button", { name: "Keep the folder" })).toBeEnabled();
  await page.getByRole("button", { name: "Delete folder" }).click();
  await expect(toast(page, "No files were deleted.")).toBeVisible();
  expect(await drive.paths()).toEqual(["outside.txt"]);
});

test("a delete with nothing left to do says so before it is closed", async ({ page, client, signIn }) => {
  const drive = await emptied(page, client, signIn, "notes");
  await expect(page.getByText("Approving this request would change nothing.")).toBeVisible();
  await expect(title(page)).toHaveText("Review request");
  await page.getByRole("button", { name: "Close request" }).click();
  await expect(toast(page, "Closed. Nothing was changed.")).toBeVisible();
  expect(await drive.paths()).toEqual(["outside.txt"]);
});
