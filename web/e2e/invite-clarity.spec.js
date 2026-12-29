import { dialog, expect, test } from "./helpers.js";

test.use({ seed: "empty" });

const VIEWPORTS = [
  ["a desktop", { width: 1280, height: 720 }],
  ["a small laptop", { width: 1024, height: 640 }],
  ["a narrow window", { width: 640, height: 568 }],
];

async function fitsDialog(box) {
  expect(await box.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await expect(box.getByRole("button", { name: "Done" })).toBeInViewport({ ratio: 1 });
}

for (const [label, size] of VIEWPORTS) {
  test(`host-only and private-network invite links explain reachability on ${label}`, async ({ page, client, signIn }) => {
    await page.setViewportSize(size);
    const drive = await client.drive();
    await signIn();
    await page.goto(drive.url("", "people"));

    // 1. Host-only link: explains why another computer cannot open it while preserving copy, expiry, and invite identity.
    let serverWrites = 0;
    await page.route("**/v1/server", (route) => {
      if (route.request().method() !== "GET") {
        serverWrites++;
        return route.abort();
      }
      return route.continue();
    });

    await page.getByRole("button", { name: "Invite someone" }).click();
    const box = dialog(page);
    await expect(box).toContainText("Only this computer can open it.");
    await expect(box.getByRole("button", { name: "Let others in…" })).toBeVisible();
    await box.getByRole("button", { name: "Make link" }).click();
    await expect(box.getByRole("heading", { name: "Link for this computer only" })).toBeVisible();
    await expect(box.locator(".caution")).toContainText("This link only works on this computer. To use another computer, enable network access and make a new link.");
    await expect(box.getByRole("button", { name: "Copy the invite link" })).toBeFocused();
    await expect(box).toContainText(/within 7 days\. Copy the link now\. It won’t appear again\./);
    await expect(box).toContainText(/Listed as .* in Open invites/);
    await fitsDialog(box);
    await box.getByRole("button", { name: "Done" }).click();

    // 2. Private-network link with own certificate: explains LAN/VPN-only reachability and keeps cert + expiry + copy.
    await page.unroute("**/v1/server");
    await page.route("**/v1/server", async (route) => {
      if (route.request().method() !== "GET") {
        serverWrites++;
        return route.abort();
      }
      await route.fulfill({ json: { url: "https://192.168.1.5:7421", share: true } });
    });
    await page.route("**" + drive.base + "/invites", async (route) => {
      if (route.request().method() !== "POST") return route.continue();
      const response = await route.fetch();
      const invite = await response.json();
      const code = new URL(invite.url).hash.slice(1).split(".")[0];
      await route.fulfill({ response, json: { ...invite, url: `https://192.168.1.5:7421/join#${code}.abc123` } });
    });

    await page.getByRole("button", { name: "Invite someone" }).click();
    await expect(box).toContainText("Use the server’s network or VPN.");
    await expect(box.getByRole("button", { name: "Let others in…" })).toHaveCount(0);
    await box.getByRole("button", { name: "Make link" }).click();
    await expect(box.getByRole("heading", { name: "Private network link" })).toBeVisible();
    await expect(box.locator(".caution")).toContainText("Join the server’s network or connect to its VPN before opening this link.");
    await expect(box).toContainText("The browser there will warn that it does not know this server's certificate; bonito join does not.");
    const link = await box.getByRole("group", { name: "Invite link" }).innerText();
    expect(link).toMatch(/^https:\/\/192\.168\.1\.5:7421\/join#.+\.abc123$/);
    await expect(box).toContainText(/within 7 days\. Copy the link now\. It won’t appear again\./);
    await expect(box).toContainText(/Listed as .* in Open invites/);
    await fitsDialog(box);
    await box.getByRole("button", { name: "Done" }).click();
    expect(serverWrites).toBe(0);
  });

  test(`sign-in links explain host-only and private-network reachability on ${label}`, async ({ page, client, signIn }) => {
    await page.setViewportSize(size);
    const drive = await client.drive();
    await signIn();
    await page.goto(drive.url("", "access"));

    // 1. Host-only sign-in link on real server.
    await page.getByRole("button", { name: "Sign in another browser" }).click();
    const box = dialog(page);
    await expect(box.getByRole("heading", { name: "Link for this computer only" })).toBeVisible();
    await expect(box).toContainText(/This single-use link signs the other browser in as you\. It expires in /);
    await expect(box.getByRole("group", { name: "Sign-in link" })).toBeVisible();
    await expect(box.getByRole("button", { name: "Copy the sign-in link" })).toBeFocused();
    await expect(box.locator(".caution")).toContainText("This link only works on this computer. To use another computer, enable network access and make a new link.");
    await fitsDialog(box);
    await box.getByRole("button", { name: "Done" }).click();

    // 2. Private-network sign-in link with own certificate (synthetic response, never visited).
    await page.route("**/v1/session/links", async (route) => {
      if (route.request().method() !== "POST") return route.continue();
      const response = await route.fetch();
      const made = await response.json();
      const code = new URL(made.url).hash.slice(1).split(".")[0];
      await route.fulfill({ response, json: { ...made, url: `https://100.64.0.5:7421/signin#${code}.fp99` } });
    }, { times: 1 });

    await page.getByRole("button", { name: "Sign in another browser" }).click();
    await expect(box.getByRole("heading", { name: "Private network link" })).toBeVisible();
    await expect(box).toContainText(/This single-use link signs the other browser in as you\. It expires in /);
    expect(await box.getByRole("group", { name: "Sign-in link" }).innerText()).toMatch(/^https:\/\/100\.64\.0\.5:7421\/signin#.+\.fp99$/);
    await expect(box.locator(".caution")).toContainText("Join the server’s network or connect to its VPN before opening this link.");
    await expect(box).toContainText("The browser there will warn that it does not know this server's certificate; bonito join does not.");
    await fitsDialog(box);
    await box.getByRole("button", { name: "Done" }).click();

    // 3. Public-looking sign-in link: preserves original heading without inferring reachability.
    await page.route("**/v1/session/links", async (route) => {
      if (route.request().method() !== "POST") return route.continue();
      const response = await route.fetch();
      const made = await response.json();
      const code = new URL(made.url).hash.slice(1).split(".")[0];
      await route.fulfill({ response, json: { ...made, url: `https://drive.example.test/signin#${code}` } });
    }, { times: 1 });

    await page.getByRole("button", { name: "Sign in another browser" }).click();
    await expect(box.getByRole("heading", { name: "Sign in another browser" })).toBeVisible();
    await expect(box.locator(".caution")).toHaveCount(0);
    await expect(box).not.toContainText(/certificate|this computer|network or VPN|reachable/i);
    await fitsDialog(box);
    await box.getByRole("button", { name: "Done" }).click();
  });
}
