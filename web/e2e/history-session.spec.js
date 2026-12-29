import { Client, expect, test } from "./helpers.js";

for (const width of [1280, 640]) {
  test(`History names the session of the selected save at ${width}px`, async ({ page, client, signIn }) => {
    await page.setViewportSize({ width, height: 800 });
    const drive = await client.drive({ "orders.txt": "first\n" });
    const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
    const bot = new Client({ url: client.url, token: secret });
    const saves = [];
    for (const session of ["alpha", "beta"]) {
      const { rev } = await drive.stat("orders.txt");
      await bot.send("PUT", `${drive.base}/files/orders.txt?base=${rev}`, `order ${rev}\n`, { "Bonito-Session": session });
      saves.push({ session, rev: (await drive.stat("orders.txt")).rev });
    }
    await drive.write("orders.txt", "later\n");
    await signIn();
    const history = page.getByRole("complementary", { name: "History" });
    const selected = history.locator('button[aria-current="true"]');
    for (const { session, rev } of saves) {
      await page.goto(`${drive.url("orders.txt")}?v=${rev}`);
      await expect(selected).toContainText("Writer");
      await expect(selected).toContainText(`Session ${session}`);
      await expect(history.getByText(/^Session /)).toHaveCount(1);
    }
    await history.getByRole("listitem").last().getByRole("button").click();
    await expect(page.locator(".file-body .code")).toHaveText("first\n");
    await expect(history.getByText(/^Session /)).toHaveCount(0);
  });
}
