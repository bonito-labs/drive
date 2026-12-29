import { Client, dialog, expect, test, toast } from "./helpers.js";

const content = (text) => ({ size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") });

async function agentOf(client, drive, label = "Codex") {
  const { secret } = await client.send("POST", "/v1/tokens", { label, kind: "agent", grants: [{ drive: drive.id, write: true }] });
  return new Client({ url: client.url, token: secret });
}

test("a change under a rule waits, shows itself with its hidden characters, and is allowed or refused", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "terms/price.md": "The price is 10.\n", "a.txt": "a" });
  const { rev } = await client.send("GET", `${drive.base}/rules`);
  await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "own", name: "Terms need a look", where: ["terms/"], effect: "hold" }] });
  const bot = await agentOf(client, drive);
  const { id, rev: base } = await drive.stat("terms/price.md");
  const ask = (text) => bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), message: "New price", ops: [{ kind: "put", id, base, content: content(text) }] });

  await signIn();
  await page.goto(drive.url());
  await expect(page.getByRole("link", { name: /^Needs you/ })).toHaveCount(0);
  await expect(ask("The price is 1​2.\n")).rejects.toThrow(/held/);
  // The server says so. Nobody has to come back to the page first.
  await page.getByRole("link", { name: /^Needs you/ }).click();
  await expect(page.getByRole("heading", { name: "Change price.md" })).toBeVisible();
  await expect(page.locator("main")).toContainText("Terms need a look");
  await expect(page.locator(".line.del")).toContainText("The price is 10.");
  await expect(page.locator(".line.add")).toContainText("The price is 1hidden character2.");
  await page.getByRole("button", { name: "Refuse" }).click();
  await expect(toast(page, "Refused. Nothing was changed.")).toBeVisible();
  expect(await drive.read("terms/price.md")).toBe("The price is 10.\n");

  await expect(ask("The price is 14.\n")).rejects.toThrow(/held/);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(toast(page, "Allowed.")).toBeVisible();
  expect(await drive.read("terms/price.md")).toBe("The price is 14.\n");

  await expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops: [{ kind: "put", path: "terms/more.md", content: content("More.\n") }] })).rejects.toThrow(/held/);
  await page.getByRole("link", { name: /^Needs you/ }).click();
  await expect(page.getByRole("heading", { name: "Add more.md" })).toBeVisible();
});

test("a link to a file is made, read by anyone, and stopped", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes.md": "for you" });
  const { id } = await drive.stat("notes.md");
  const earlier = await client.send("POST", `${drive.base}/links`, { id });
  await signIn();
  await page.goto(drive.url());
  await page.getByRole("row").filter({ hasText: "notes.md" }).click({ button: "right" });
  await page.getByRole("menuitem", { name: "Share…" }).click();
  await dialog(page).getByRole("combobox").selectOption("7 days");
  await dialog(page).getByRole("button", { name: "Copy link", exact: true }).click();
  const url = await dialog(page).getByRole("group", { name: "Link" }).textContent();
  expect(await (await fetch(url)).text()).toBe("for you");
  const links = dialog(page).getByRole("listitem");
  await expect(links).toHaveCount(2);
  await expect(links.first()).toContainText("The link above works until");
  await expect(links.last()).toContainText("Made");
  await links.first().getByRole("button", { name: "Stop link" }).click();
  await expect(links).toHaveCount(1);
  expect((await fetch(url)).status).toBe(404);
  expect((await fetch(earlier.url)).status).toBe(200);
});

test("an agent's access is made longer", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.txt": "a" });
  const { info } = await client.send("POST", "/v1/tokens", { label: "Night job", kind: "agent", grants: [{ drive: drive.id, write: true }], ttl: 3600e9 });
  await signIn();
  await page.goto(drive.url("", "access"));
  await page.getByRole("button", { name: /^Night job expires in/ }).click();
  await page.getByRole("menuitem", { name: "Until it is removed" }).click();
  await expect(toast(page, "Night job works until you remove it.")).toBeVisible();
  await expect(page.getByRole("button", { name: /^Night job expires in/ })).toHaveCount(0);
  const { tokens } = await client.send("GET", "/v1/tokens");
  expect(tokens.find((token) => token.id === info.id)).not.toHaveProperty("expires");
});

test("search finds words in any order, the best file first, and says what it could not read", async ({ page, client, signIn }) => {
  const drive = await client.drive({
    "notes/plan.md": "# Plan\n\nThe harbour survey is in May.\n",
    "notes/survey.md": "# Surveys\n\nEvery survey of the harbour, by year. Harbour surveys take a day.\n",
    "notes/other.md": "nothing here\n",
  });
  await page.route(/\/search$/, async (route) => {
    const answer = await route.fetch();
    await route.fulfill({ response: answer, json: { ...(await answer.json()), unread: 2 } });
  });
  await signIn();
  await page.goto(`${drive.url("", "search")}?q=harbour%20survey`);
  const files = page.getByRole("gridcell").filter({ has: page.locator("mark") });
  await expect(files.filter({ hasText: "survey.md" })).toHaveCount(1);
  await expect(files.filter({ hasText: "plan.md" })).toHaveCount(1);
  await expect(page.getByText("2 files could not be read, so what is in them is missing here.")).toBeVisible();
  // Part of a word, as when somebody is still typing.
  await page.getByRole("searchbox").fill("arbou");
  // The earlier results have two files too.
  await expect(files.locator("mark").first()).toHaveText(/^arbou$/i);
  await expect(files).toHaveCount(2);
  await page.unrouteAll({ behavior: "wait" });
});

test("a double click on Allow does not answer the next one too", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "terms/one.md": "1\n", "terms/two.md": "2\n" });
  const { rev } = await client.send("GET", `${drive.base}/rules`);
  await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "own", name: "Terms", where: ["terms/"], effect: "hold" }] });
  const bot = await agentOf(client, drive);
  for (const name of ["one", "two"]) {
    const { id, rev: base } = await drive.stat(`terms/${name}.md`);
    await expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops: [{ kind: "put", id, base, content: content("new\n") }] })).rejects.toThrow(/held/);
  }
  await signIn();
  await page.goto(drive.url("", "needs"));
  const allow = page.getByRole("button", { name: "Allow", includeHidden: true });
  await expect(page.getByRole("heading", { name: "Change two.md" })).toBeVisible();
  await expect(allow).toBeEnabled();
  const { x, y, width, height } = await allow.boundingBox();
  await page.evaluate(([x, y]) => {
    // Clicks on whatever is there from the moment the next one opens.
    let since;
    const timer = setInterval(() => {
      if (!document.body.textContent.includes("Change one.md")) return;
      since ??= performance.now();
      if (performance.now() - since > 300) clearInterval(timer);
      else document.elementFromPoint(x, y)?.closest("button")?.click();
    });
  }, [x + width / 2, y + height / 2]);
  await allow.click();
  await expect(toast(page, "Allowed.")).toBeVisible();
  await page.waitForTimeout(400);
  expect(await drive.read("terms/two.md")).toBe("new\n");
  expect(await drive.read("terms/one.md")).toBe("1\n");
  await page.getByRole("button", { name: "Allow" }).click();
  await expect.poll(() => drive.read("terms/one.md")).toBe("new\n");
});
