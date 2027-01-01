import { Client, Drive, expect, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

test("review inbox groups requests and opens a draft without preloading other reviews", async ({ client, page, signIn }) => {
  const drive = await client.drive();
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Codex", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const agent = new Client({ url: client.url, token: secret });
  const draft = async (name) => {
    const { id } = await agent.send("POST", `${drive.base}/drafts`, { name });
    return new Drive(agent, id, name);
  };
  const work = await draft("Pricing");
  await work.write("prices.md", "$29");
  await work.write("plan.md", "$29");
  const { seq, round } = await agent.send("GET", `${work.base}/review`);
  await agent.send("POST", `${work.base}/ask`, { seq, round });
  await (await draft("Notes")).write("notes.md", "Next steps");
  await draft("Unchanged");
  const reads = [];
  page.on("request", (request) => { if (request.url().endsWith("/review")) reads.push(request.url()); });
  await signIn();
  await page.goto(drive.url());
  const inbox = page.getByRole("link", { name: "Review inbox" });
  await inbox.click();
  await expect(page).toHaveURL(drive.url("", "inbox"));
  await expect(page.locator("main [role=status]")).toHaveText("2 drafts · 3 changes");
  const requested = page.getByRole("list", { name: "Review requested" }).getByRole("link");
  await expect(requested).toContainText("Pricing");
  await expect(requested).toContainText("Codex asked for a review");
  await expect(page.getByRole("list", { name: "Other drafts" })).toContainText("Notes");
  expect(reads).toEqual([]);
  await requested.click();
  await expect(page).toHaveURL(drive.url(`draft/${work.id}`, "needs"));
  await page.getByRole("button", { name: "Accept all", exact: true }).click();
  await expect(toast(page, "2 changes accepted.")).toBeVisible();
  await inbox.click();
  await expect(page.locator("main [role=status]")).toHaveText("1 draft · 1 change");
  await expect(page.getByRole("heading", { name: "Review requested" })).toHaveCount(0);
});

test("an empty inbox distinguishes a failed request from a drive with no drafts", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  await signIn();
  await page.route(`**${drive.base}/drafts`, (route) => route.fulfill({ status: 200, body: "invalid json" }));
  await page.goto(drive.url("", "inbox"));
  await expect(page.getByText(/Couldn’t refresh drafts/)).toBeVisible();
  await expect(page.getByRole("heading", { name: "No drafts to review" })).toHaveCount(0);
  await page.unroute(`**${drive.base}/drafts`);
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByRole("heading", { name: "No drafts to review" })).toBeVisible();
});
