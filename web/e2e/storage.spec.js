import { createServer } from "node:http";
import { Client, expect, test } from "./helpers.js";

/** Enough of S3 for a server's files. Only `key` may use it. */
async function bucket(key) {
  const held = new Map();
  const state = { key, held };
  const server = createServer((request, response) => {
    const chunks = [];
    request.on("data", (chunk) => chunks.push(chunk)).on("end", () => {
      const { pathname, searchParams } = new URL(request.url, "http://bucket");
      if (!request.headers.authorization?.includes(`Credential=${state.key}/`)) return response.writeHead(403).end("<Error><Code>AccessDenied</Code></Error>");
      if (searchParams.has("list-type")) return response.end("<ListBucketResult></ListBucketResult>");
      if (request.method === "PUT") held.set(pathname, Buffer.concat(chunks));
      else if (request.method === "DELETE") held.delete(pathname);
      else if (!held.has(pathname)) return response.writeHead(404).end();
      else {
        const [from, to] = request.headers.range?.match(/\d+/g)?.map(Number) ?? [0, Infinity];
        const all = held.get(pathname);
        const part = all.subarray(from, to + 1);
        return response.writeHead(request.headers.range ? 206 : 200, { "Content-Length": part.length }).end(request.method === "HEAD" ? undefined : part);
      }
      response.end();
    });
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return Object.assign(state, { url: `http://127.0.0.1:${server.address().port}`, stop: () => server.close() });
}

async function open(page, client) {
  const { url } = await client.send("POST", "/v1/session/links", {});
  await page.goto(url);
  await expect(page.locator(".app > main")).toBeVisible();
  await page.keyboard.press("ControlOrMeta+,");
  await page.getByRole("dialog", { name: "Settings" }).getByRole("link", { name: "Storage" }).click();
  return page.getByRole("main", { name: "Storage" });
}

test("the administrator links a bucket, its files move there, and the keys can change", async ({ page, viewerServer, stopping, problems }) => {
  problems.allow(/401|400/);
  const store = await bucket("first");
  stopping.push(store.stop);
  const client = new Client(viewerServer);
  const storage = await open(page, client);
  await storage.getByRole("button", { name: "Other" }).click();
  await storage.getByRole("button", { name: "Link", exact: true }).click();
  await expect(storage.getByRole("alert")).toHaveText("Enter an address that starts with https://.");
  await expect(storage.getByLabel("Endpoint")).toBeFocused();
  await storage.getByLabel("Endpoint").fill(store.url);
  await storage.getByLabel("Bucket").fill("team/files");
  await storage.getByLabel("Access key ID").fill("wrong");
  await storage.getByLabel("Secret access key").fill("secret");
  await page.keyboard.press("Enter");
  await expect(storage.locator(".notice")).toContainText("AccessDenied");
  await expect(storage.getByLabel("Bucket")).toHaveValue("team/files");
  await storage.getByLabel("Access key ID").fill("first");
  await storage.getByRole("button", { name: "Link", exact: true }).click();
  await expect(storage.getByRole("status")).toHaveText("All large files are in the bucket");
  await expect(storage.locator("dd").first()).toHaveText(new URL(store.url).host);
  await expect(storage).toContainText("team/files");
  // The seed has files larger than what the database takes.
  expect([...store.held.keys()].every((key) => key.startsWith("/team/files/"))).toBe(true);
  expect(store.held.size).toBeGreaterThan(1);

  store.key = "second";
  await storage.getByRole("button", { name: "Change keys" }).click();
  await expect(storage.getByLabel("Bucket")).toHaveCount(0);
  await storage.getByLabel("Access key ID").fill("second");
  await storage.getByLabel("Secret access key").fill("secret");
  await storage.getByRole("button", { name: "Save keys" }).click();
  await expect(storage.getByRole("button", { name: "Change keys" })).toBeVisible();
  expect((await client.send("GET", "/v1/storage")).bucket).toContain("team/files");
});

test("a new bucket is told apart from storage that all computers share", async ({ page, viewerServer, problems }) => {
  problems.allow(/401/);
  const storage = await open(page, new Client(viewerServer));
  await expect(storage).toContainText("Your other computers still need this one on.");
  await expect(storage.getByRole("group", { name: "Command" })).toHaveText("bonito cloud connect");
  await expect(storage.getByRole("button", { name: "Copy the command" })).toBeVisible();
});

test("drives in shared storage show where they are, how it goes and what they take here", async ({ page, viewerServer, problems }) => {
  problems.allow(/401|503/);
  const shared = { address: "https://abcdefgh.supabase.co", name: "abcdefgh.supabase.co", space: { database: 5e6, kept: 2e9, most: 7e9, earlier: 3e9 } };
  const asked = [];
  let refuse = false;
  await page.route("**/v1/storage", (route) => route.fulfill({ json: { shared } }));
  await page.route("**/v1/storage/limit", (route) => {
    asked.push(route.request().postDataJSON());
    if (refuse) return route.fulfill({ status: 503, json: { error: { code: "unavailable", message: "The storage does not answer." } } });
    shared.space = { ...shared.space, most: asked.at(-1).bytes, earlier: 0 };
    return route.fulfill({ json: { shared } });
  });
  const storage = await open(page, new Client(viewerServer));
  await expect(storage).toContainText("shared between your computers");
  await expect(storage.getByRole("status")).toHaveText("Up to date");
  await expect(storage.locator("form")).toHaveCount(0);
  await expect(storage.locator("dd")).toHaveText(["abcdefgh.supabase.co", "Up to date", "2 GB", "3 GB"]);
  const limit = storage.getByRole("combobox", { name: "Keep large files here up to" });
  await expect(limit).toHaveValue("7000000000");
  await expect(storage).toContainText("also removes the old copies");
  await limit.selectOption("5 GB");
  await expect(storage).not.toContainText("ld copies");
  expect(asked).toEqual([{ bytes: 5e9 }]);
  refuse = true;
  await limit.selectOption("25 GB");
  await expect(limit).toBeEnabled({ timeout: 20_000 });
  await expect(limit).toHaveValue("5000000000");

  Object.assign(shared, { problem: "key", message: "The saved key for abcdefgh.supabase.co does not work any more. Run bonito cloud connect and enter the new one." });
  await expect(storage.getByRole("status")).toHaveText("Key refused", { timeout: 10_000 });
  await expect(storage.locator(".notice")).toContainText("Run bonito cloud connect");
  Object.assign(shared, { problem: "offline", message: "This computer is offline." });
  await expect(storage.getByRole("status")).toHaveText("Offline", { timeout: 10_000 });
});

test("storage keeps checking until the server finishes scanning for files", async ({ page, viewerServer, problems }) => {
  problems.allow(/401/);
  const status = { bucket: "s3://files?region=x", moving: true };
  await page.route("**/v1/storage", (route) => route.fulfill({ json: status }));
  const storage = await open(page, new Client(viewerServer));
  const progress = storage.getByRole("status");
  await expect(progress).toHaveText("Checking for files to move…");
  Object.assign(status, { blocks: 1, bytes: 2048 });
  await expect(progress).toContainText("Moving,");
  delete status.moving;
  delete status.blocks;
  delete status.bytes;
  await expect(progress).toHaveText("All large files are in the bucket");
});

test("a bucket that refuses its keys says so", async ({ page, viewerServer, problems }) => {
  problems.allow(/401/);
  await page.route("**/v1/storage", (route) => route.fulfill({ json: { bucket: "s3://files?region=x", damaged: 1, problem: "The service refused these keys." } }));
  const storage = await open(page, new Client(viewerServer));
  await expect(storage.locator(".notice")).toHaveText("The service refused these keys.");
  await expect(storage.getByRole("status")).toHaveText("1 damaged part of files stayed on this server");
  await expect(storage.getByRole("button", { name: "Change keys" })).toBeVisible();
});

test("only the administrator sees Storage", async ({ page, viewerServer, problems }) => {
  problems.allow(/401/);
  await page.goto(viewerServer.viewer_signin);
  await expect(page.locator(".app > main")).toBeVisible();
  await page.keyboard.press("ControlOrMeta+,");
  const settings = page.getByRole("dialog", { name: "Settings" });
  await expect(settings.getByRole("link", { name: "Preferences" })).toBeVisible();
  await expect(settings.getByRole("link", { name: "Storage" })).toHaveCount(0);
});
