import { dialog, expect, test } from "./helpers.js";

test.use({ seed: "empty" });

// The server may start or stop sharing while the form is open. The link's address decides.
for (const [status, local] of [["pending", true], ["shared", true], ["local", false]]) {
  test(`the invite heading follows the returned address when network status was ${status}`, async ({ page, client, signIn }) => {
    await page.setViewportSize({ width: 640, height: 568 });
    const drive = await client.drive();
    await signIn();
    await page.goto(drive.url("", "people"));
    const pending = Promise.withResolvers();
    let writes = 0;
    await page.route("**/v1/server", async (route) => {
      if (route.request().method() !== "GET") {
        writes++;
        return route.abort();
      }
      if (status === "pending") {
        pending.resolve(route);
        return;
      }
      await route.fulfill({ json: { url: client.url, share: status === "shared" } });
    });
    // Make a real invite. Change only the advertised address, without ever visiting it.
    if (!local) await page.route("**" + drive.base + "/invites", async (route) => {
      if (route.request().method() !== "POST") return route.continue();
      const response = await route.fetch();
      const invite = await response.json();
      const address = new URL(invite.url);
      address.hostname = "drive.example.test";
      await route.fulfill({ response, json: { ...invite, url: address.href } });
    });

    await page.getByRole("button", { name: "Invite someone" }).click();
    const box = dialog(page);
    const read = status === "pending" ? await pending.promise : null;
    try {
      const message = read ? "Checking network access…" : status === "shared" ? "One person can use this link." : "Only this computer can open it.";
      await expect(box).toContainText(message);
      await box.getByRole("button", { name: "Make link" }).press("Enter");
      const copy = box.getByRole("button", { name: "Copy the invite link" });
      await expect(copy).toBeFocused();
      const link = await box.getByRole("group", { name: "Invite link" }).innerText();
      expect(new URL(link).hostname).toBe(local ? new URL(client.url).hostname : "drive.example.test");
      expect(await box.getByRole("heading").innerText()).toBe(local ? "Link for this computer only" : "Send this link");
      await expect(box.getByText("This link only works on this computer.")).toHaveCount(local ? 1 : 0);
      await expect(box.getByRole("button", { name: "Done" })).toBeInViewport({ ratio: 1 });
    } finally {
      if (read) await read.fulfill({ json: { url: client.url, share: true } });
    }
    if (read) {
      expect(await (await read.request().response()).json()).toMatchObject({ share: true });
      await expect(box.getByRole("heading")).toHaveText("Link for this computer only");
    }
    await box.getByRole("button", { name: "Done" }).press("Enter");
    expect(writes).toBe(0);
  });
}
