import { expect, test, toast } from "./helpers.js";

for (const partial of [false, true]) {
  const label = partial ? "when the last restore is stale" : "when both restores succeed";
  test(`Undo protects a file added between batches ${label}`, async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 409 .*\/commits/);
    const drive = await client.drive({ "alpha/original.txt": "original" });
    const { id } = await drive.stat("alpha");
    const content = { size: 1, inline: Buffer.from("x").toString("base64") };
    const files = Array.from({ length: 1000 }, (_, i) => ({ kind: "put", path: `file-${i}.txt`, content }));
    const { results } = await drive.commit(files);
    const ops = results.map(({ entry }) => ({ kind: "delete", id: entry.id, base: entry.rev }));
    const { seq } = await client.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), deletes: "meant", ops });
    await drive.commit([{ kind: "delete", id, base: seq }]);

    await signIn();
    await page.goto(drive.url("", "trash"));
    const grid = page.getByRole("grid", { name: "Deleted files and folders" });
    await expect(grid).toHaveAttribute("aria-rowcount", "1002");
    await grid.focus();
    await page.keyboard.press("ControlOrMeta+a");
    await expect(page.getByText("1,001 items selected")).toBeVisible();

    const restores = [], deletes = [];
    let other;
    await page.route(`**${drive.base}/commits`, async (route) => {
      const { ops } = route.request().postDataJSON();
      try {
        if (ops[0].kind === "delete") deletes.push(...ops);
        if (ops[0].kind !== "restore") return;
        restores.push(ops);
        if (restores.length === 2 && ops.length === 1) {
          expect((await drive.stat("alpha")).id).toBe(id);
          await drive.write("alpha/later.txt", "added by someone else");
          if (partial) {
            other = (await drive.commit(ops)).results[0].entry;
            await drive.write(other.path, "updated elsewhere");
          }
        }
      } finally {
        await route.continue();
      }
    });
    await page.getByRole("button", { name: "Put back", exact: true }).click();
    const back = toast(page, partial ? "Put back 1,000 of 1,001 items." : "Put back 1,001 items.");
    await expect(back).toBeVisible();
    expect(restores.map((batch) => batch.length)).toEqual([1000, 1]);
    if (partial) await toast(page, "It changed just now").getByRole("button", { name: "Dismiss" }).click();
    await back.getByRole("button", { name: "Undo" }).click();
    await expect(toast(page, /It changed just now|Moved 1,001 items to the trash again/)).toBeVisible();
    const restored = new Set((partial ? restores[0] : restores.flat()).map((op) => op.id));
    expect(deletes.length).toBe(restored.size);
    for (const op of deletes) restored.delete(op.id);
    expect(restored.size).toBe(0);
    expect(await drive.read("alpha/later.txt")).toBe("added by someone else");
    expect(await drive.read("alpha/original.txt")).toBe("original");
    expect((await drive.stat("alpha")).id).toBe(id);
    if (partial) expect(await drive.read(other.path)).toBe("updated elsewhere");
    else await expect(toast(page, "Moved 1,000 of 1,001 items to the trash again.")).toBeVisible();
    await expect(toast(page, "It changed just now")).toBeVisible();
  });
}
