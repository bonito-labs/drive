import { Client, Drive, expect, test } from "./helpers.js";
import { disconnect } from "./offline.js";

test.use({ seed: "empty" });

for (const before of [true, false]) for (const lost of [false, true]) {
  test(`Choose all leaves out a file added ${before ? "before" : "after"} resolution with a ${lost ? "lost" : "normal"} reply`, async ({ page, client, signIn, problems }) => {
    const drive = await client.drive({ "plan.txt": "Rome" });
    const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
    const writer = new Client({ url: client.url, token: secret });
    const { id, name } = await writer.send("POST", drive.base + "/drafts", { name: "Trip" });
    const work = new Drive(writer, id, name);
    await work.write("plan.txt", "Milan");
    await work.write("extra.txt", "original");
    await drive.write("plan.txt", "Venice");
    const review = await client.send("POST", work.base + "/update");
    await signIn();
    await page.goto(drive.url(id, "drafts"));
    const choose = (path) => page.getByRole("checkbox", { name: "Choose " + path, exact: true });
    await choose("all").uncheck();
    await choose("all").check();
    await expect(choose("extra.txt")).toBeChecked();
    await expect(choose("plan.txt")).toBeDisabled();
    await expect(choose("z.txt")).toHaveCount(0);

    const url = client.url + work.base;
    let body, done;
    await page.route(url + "/commits", async (route) => {
      body = route.request().postDataJSON();
      if (before) await work.write("z.txt", "new");
      const response = await route.fetch();
      expect(response.status()).toBe(200);
      done = await response.json();
      if (!before) await work.write("z.txt", "new");
      if (lost) await disconnect(route, problems);
      else await route.fulfill({ response });
    }, { times: 1 });
    const committed = page.waitForResponse(url + "/commits");
    const updated = page.waitForResponse(url + "/update");
    await page.getByRole("button", { name: "Use the draft's" }).click();
    const reply = await committed;
    expect(reply.request().postDataJSON()).toEqual(body);
    expect(await reply.json()).toEqual(done);
    const next = await (await updated).json();
    expect(done.seq).toBe(review.seq + (before ? 2 : 1));
    expect(next.seq).toBe(review.seq + 2);
    await expect(choose("plan.txt")).toBeChecked();
    await expect(choose("extra.txt")).toBeChecked();
    await expect(choose("z.txt")).toBeVisible();
    await expect(choose("z.txt")).not.toBeChecked();
    await expect(choose("all")).toHaveJSProperty("indeterminate", true);

    const accepted = page.waitForResponse(url + "/accept");
    await page.getByRole("button", { name: "Accept 2" }).click();
    const response = await accepted;
    const only = review.changed.map((one) => one.entry.id);
    expect(response.request().postDataJSON()).toEqual({ key: expect.any(String), seq: next.seq, base: next.base, opening: next.opening, only });
    expect((await response.json()).accepted).toBe(2);
    expect(await drive.paths()).toEqual(["extra.txt", "plan.txt"]);
    expect(await drive.read("plan.txt")).toBe("Milan");
    expect(await drive.read("extra.txt")).toBe("original");
    expect(await work.read("z.txt")).toBe("new");
  });
}
