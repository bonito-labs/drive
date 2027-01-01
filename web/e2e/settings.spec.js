import { dialog, drivesNav, expect, forgive, link, test } from "./helpers.js";

const popup = (page) => page.getByRole("dialog", { name: "Settings", exact: true });
const gear = (page) => page.getByRole("button", { name: "Settings", exact: true });
const close = (page) => popup(page).getByRole("button", { name: "Close Settings" });
const section = (page, name) => popup(page).getByRole("navigation").getByRole("link", { name, exact: true });

async function manageDrive(page, drive) {
  await section(page, "My drives").click();
  const row = popup(page).getByRole("main").getByRole("link", { name: drive.name });
  await expect(row).toHaveAttribute("href", `/settings/${drive.id}/drive`);
  await row.click();
  await expect(popup(page).getByRole("heading", { name: drive.name, exact: true })).toBeVisible();
}

test("manage another drive without leaving the editor or changing which drive opens next", async ({ page, signIn, client }) => {
  const work = await client.drive({ "order.txt": "400 copies" });
  const other = await client.drive({ "Proofs/": "" });
  await signIn();
  const url = work.url("order.txt") + "?edit=1";
  await page.goto(url);
  const editor = page.getByRole("textbox", { name: "Text of order.txt" });
  await editor.fill("400 with foil");
  const original = await editor.elementHandle();
  await editor.press("Control+,");
  await manageDrive(page, other);
  await expect(page).toHaveURL(url);
  const box = popup(page);
  await expect(box.getByText("Owner", { exact: true })).toBeVisible();
  await expect(box.getByRole("link", { name: "Open drive" })).toHaveAttribute("href", `/files/${other.id}`);
  await box.getByRole("button", { name: "Rename drive" }).click();
  const renamed = other.name + " proofs";
  await dialog(page).getByRole("textbox").fill(renamed);
  await dialog(page).getByRole("button", { name: "Rename" }).click();
  await expect(box.getByRole("heading", { name: renamed, exact: true })).toBeVisible();
  await expect(page).toHaveTitle(renamed + " - Settings - Bonito Drive");
  expect((await client.send("GET", other.base)).name).toBe(renamed);
  expect((await client.send("GET", work.base)).name).toBe(work.name);
  await box.getByRole("button", { name: /^People/ }).click();
  await expect(box.getByRole("heading", { name: renamed + " Only you" })).toBeVisible();
  await box.getByRole("button", { name: "Invite someone" }).click();
  await expect(dialog(page)).toHaveAccessibleName("Invite someone to " + renamed);
  await page.keyboard.press("Escape");
  await section(page, "Agents and devices").click();
  await expect(box.getByRole("heading", { name: "Folder rules for " + renamed })).toBeVisible();
  await box.getByRole("button", { name: "Connect an agent" }).click();
  await dialog(page).getByRole("combobox", { name: "Agent" }).selectOption({ label: "A sandbox or script" });
  await dialog(page).getByRole("combobox", { name: "Access to" }).selectOption("folder");
  await expect(dialog(page).last().getByRole("button", { name: "Proofs" })).toBeVisible();
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await box.getByRole("button", { name: "Back to " + renamed }).click();
  await expect(box.getByRole("button", { name: "Back to My drives" })).toBeVisible();
  await expect(page).toHaveURL(url);
  await close(page).click();
  await expect(editor).toBeFocused();
  await expect(editor).toHaveValue("400 with foil");
  expect(await original.evaluate((node) => node.isConnected)).toBe(true);
  expect(await work.read("order.txt")).toBe("400 copies");
  await page.goto(client.url);
  await expect(page).toHaveURL(work.url());
});

test("drive details in a narrow window set and clear the same startup choice as My drives", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Work/notes.txt": "Ready" });
  const target = await client.drive();
  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  await page.goto(drive.url("Work"));
  await gear(page).click();
  await manageDrive(page, target);
  const box = popup(page);
  const startup = box.getByRole("switch", { name: /Open at startup/ });
  await startup.check();
  await expect(box.getByRole("link", { name: "Open drive" })).toBeInViewport({ ratio: 1 });
  await expect(box.getByRole("button", { name: "Agents and devices" })).toBeInViewport({ ratio: 1 });
  await expect(close(page)).toBeInViewport({ ratio: 1 });
  expect(await box.getByRole("main").evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
  await box.getByRole("button", { name: "Agents and devices" }).click();
  await expect(box.getByRole("heading", { name: "Folder rules for " + target.name })).toBeVisible();
  await box.getByRole("button", { name: "Back to " + target.name }).click();
  await expect(startup).toBeChecked();
  await box.getByRole("button", { name: "Back to My drives" }).click();
  await expect(box.getByRole("combobox", { name: "Open at startup" })).toHaveValue(target.id);
  await close(page).click();
  await expect(page).toHaveURL(drive.url("Work"));
  await page.goto(client.url);
  await expect(page).toHaveURL(target.url());
  await page.goto(target.url("drive", "settings"));
  await expect(startup).toBeChecked();
  await startup.uncheck();
  await box.getByRole("button", { name: "Back to My drives" }).click();
  await expect(box.getByRole("combobox", { name: "Open at startup" })).toHaveValue("");
});

test("removing a different drive returns to My drives and leaves the current folder open", async ({ page, client, signIn }) => {
  const current = await client.drive({ "Project/job.txt": "Current" });
  const other = await client.drive();
  await signIn();
  await page.goto(current.url("Project"));
  await gear(page).click();
  await manageDrive(page, other);
  await section(page, "People").click();
  await popup(page).getByRole("button", { name: "Drive actions" }).click();
  await page.getByRole("menuitem", { name: "Delete drive…" }).click();
  await dialog(page).getByRole("textbox").fill(other.name);
  await dialog(page).getByRole("button", { name: "Delete drive" }).click();
  const list = popup(page).getByRole("main", { name: "My drives" });
  await expect(list.getByRole("link", { name: current.name })).toBeVisible();
  await expect(list.getByRole("link", { name: other.name })).toHaveCount(0);
  await close(page).click();
  await expect(page).toHaveURL(current.url("Project"));
  await expect(link(page, "job.txt")).toBeVisible();
});

test("the open drive has settings for a viewer, and reflects a change of role", async ({ page, client, problems }) => {
  const drive = await client.drive({ "Print/order.txt": "400" });
  const { url } = await client.send("POST", drive.base + "/invites", { role: "viewer" });
  const name = "Print viewer " + drive.name;
  await page.goto(url);
  await page.getByLabel("Your name").fill(name);
  await page.getByRole("button", { name: "Join", exact: true }).click();
  await expect(page).toHaveURL(drive.url());
  forgive(problems);
  await page.goto(drive.url("Print"));
  await gear(page).click();
  await manageDrive(page, drive);
  const box = popup(page);
  const rename = box.getByRole("button", { name: "Rename drive" });
  await expect(box.getByText("Viewer", { exact: true })).toBeVisible();
  await expect(rename).toHaveCount(0);
  const { members } = await client.send("GET", drive.base + "/members");
  const member = members.find((m) => m.user.name === name);
  for (const role of ["owner", "editor"]) {
    await client.send("PUT", drive.base + "/members/" + member.user.id, { role });
    await page.evaluate(() => dispatchEvent(new Event("focus")));
    await expect(box.getByText(role === "owner" ? "Owner" : "Editor", { exact: true })).toBeVisible();
    await expect(rename).toHaveCount(role === "owner" ? 1 : 0);
  }
  await page.goBack();
  await expect(link(page, "order.txt")).toBeVisible();
  await expect(page).toHaveURL(drive.url("Print"));
  await page.goForward();
  await expect(box.getByRole("heading", { name: drive.name })).toBeVisible();
  await box.getByRole("link", { name: "Open drive" }).click();
  await expect(page).toHaveURL(drive.url());
  await expect(box).toHaveCount(0);
});

test("a saved Settings visit never manages a replacement drive with the same name", async ({ page, client, signIn }) => {
  const work = await client.drive({ "keep.txt": "original" });
  const target = await client.drive();
  await signIn();
  await page.goto(work.url());
  await gear(page).click();
  await manageDrive(page, target);
  await section(page, "People").click();
  await expect(popup(page).getByRole("button", { name: "Invite someone" })).toBeVisible();
  await page.goBack();
  await expect(link(page, "keep.txt")).toBeVisible();
  await client.send("DELETE", target.base);
  const replacement = await client.send("POST", "/v1/drives", { name: target.name });
  expect(replacement.id).not.toBe(target.id);
  await page.reload();
  await expect(link(page, "keep.txt")).toBeVisible();
  await page.goForward();
  const box = popup(page);
  await expect(box.getByText("That drive is no longer available.")).toBeVisible();
  await expect(box.getByRole("button", { name: "Invite someone" })).toHaveCount(0);
  await expect(box.getByRole("link", { name: target.name })).toHaveAttribute("href", `/settings/${replacement.id}/drive`);
  await close(page).click();
  await expect(page).toHaveURL(work.url());
});

test("Settings is one visit above the editor, including Back and Forward", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "order.txt": "400 copies" });
  await signIn();
  const url = drive.url("order.txt") + "?edit=1";
  await page.goto(url);
  const editor = page.getByRole("textbox", { name: "Text of order.txt" });
  await editor.fill("400 copies with gold foil");
  await editor.evaluate((el) => el.setSelectionRange(4, 10));
  const original = await editor.elementHandle();
  await editor.press("Control+,");
  await expect(popup(page)).toBeVisible();
  expect(await popup(page).evaluate((el) => el.matches(":modal"))).toBe(true);
  await expect(drivesNav(page)).toHaveCount(0);
  await expect(page).toHaveURL(url);
  await section(page, "Preferences").click();
  await section(page, "Agents and devices").click();
  await expect(popup(page).getByRole("heading", { name: "Devices", exact: true })).toBeVisible();
  await page.keyboard.press("Control+s");
  await page.goBack();
  await expect(popup(page)).toHaveCount(0);
  await expect(editor).toBeFocused();
  expect(await original.evaluate((el) => [el.isConnected, el.selectionStart, el.selectionEnd])).toEqual([true, 4, 10]);
  await page.goForward();
  await expect(section(page, "Agents and devices")).toHaveAttribute("aria-current", "page");
  await page.keyboard.press("Escape");
  await expect(editor).toBeFocused();
  await expect(editor).toHaveValue("400 copies with gold foil");
  expect(await drive.read("order.txt")).toBe("400 copies");
});

test("the same popup keeps a profile edit while switching sections and dismisses on the backdrop", async ({ page, signIn }) => {
  await signIn();
  await gear(page).click();
  const name = popup(page).getByLabel("Display name");
  const note = popup(page).getByText(/Past edits keep your old name/);
  await expect(note).toHaveCount(0);
  await name.fill("Ana Example");
  await expect(note).toBeVisible();
  await section(page, "My drives").click();
  await section(page, "My profile").click();
  await expect(name).toHaveValue("Ana Example");
  await page.mouse.click(6, 6);
  await expect(popup(page)).toHaveCount(0);
  await expect(gear(page)).toBeFocused();
  await gear(page).press("Meta+,");
  await expect(name).toHaveValue("Ana Ruiz");
  await close(page).click();
  await expect(gear(page)).toBeFocused();
});

test("a long access path has its own line and the header and actions stay aligned", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "order.txt": "400 copies" });
  const path = "Research/" + "Archive".repeat(12);
  await page.setViewportSize({ width: 1318, height: 836 });
  await signIn();
  await page.route("**/v1/tokens", (route) => route.fulfill({ json: { tokens: [
    { id: "runner", label: "Build runner", kind: "sandbox", grants: [{ drive: drive.id, folder: path }] },
  ] } }));
  await page.goto(drive.url());
  await drivesNav(page).getByRole("link", { name: "Agents and devices" }).click();
  const box = popup(page);
  const agent = box.getByRole("listitem").filter({ hasText: "Build runner" });
  const name = agent.getByText("Build runner", { exact: true });
  const reach = agent.getByText(drive.name + "/" + path + ", read only");
  const remove = agent.getByRole("button", { name: "Remove Build runner" });
  await expect(reach).toBeVisible();
  const rect = await box.boundingBox();
  expect(rect.width).toBeGreaterThan(1000);
  expect(rect.height).toBeGreaterThan(620);
  expect(Math.abs(rect.x * 2 + rect.width - 1318)).toBeLessThan(2);
  const left = await box.getByRole("heading", { name: "Settings", exact: true }).boundingBox();
  const right = await box.getByRole("heading", { name: "Agents and devices" }).boundingBox();
  expect(Math.abs(left.y - right.y)).toBeLessThan(2);
  const label = await name.boundingBox();
  const line = await reach.boundingBox();
  expect(line.x).toBeCloseTo(label.x, 0);
  expect(line.y).toBeGreaterThanOrEqual(label.y + label.height);
  expect(line.width).toBeGreaterThan(400);
  expect(line.x + line.width).toBeLessThan((await remove.boundingBox()).x);
  for (const width of [880, 760, 640]) {
    await page.setViewportSize({ width, height: 568 });
    await expect(remove).toBeInViewport({ ratio: 1 });
    await expect(close(page)).toBeInViewport({ ratio: 1 });
    if (width < 880) {
      const [title, button] = [await name.boundingBox(), await remove.boundingBox()];
      expect(Math.abs(title.y + title.height / 2 - button.y - button.height / 2)).toBeLessThan(2);
    }
    expect(await agent.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  }
});

test("a nested confirmation closes first, then Settings returns to the open folder", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "Work/order.txt": "400" });
  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  await page.goto(drive.url("Work"));
  await gear(page).click();
  await section(page, "People").click();
  await popup(page).getByRole("button", { name: "Invite someone" }).click();
  await expect(dialog(page)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog(page)).toHaveCount(0);
  await expect(section(page, "Keyboard shortcuts")).toBeInViewport();
  await close(page).click();
  await expect(popup(page)).toHaveCount(0);
  await expect(page).toHaveURL(drive.url("Work"));
  await expect(link(page, "order.txt")).toBeVisible();
});

test("a bookmarked section opens over the right drive and survives reload", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "saved.txt": "one" });
  await signIn();
  await page.goto(drive.url("access", "settings"));
  await expect(section(page, "Agents and devices")).toHaveAttribute("aria-current", "page");
  await section(page, "People").click();
  await page.reload();
  await expect(section(page, "People")).toHaveAttribute("aria-current", "page");
  await expect(popup(page).getByText(drive.name, { exact: true }).first()).toBeVisible();
  await close(page).click();
  await expect(link(page, "saved.txt")).toBeVisible();
  await expect(page).toHaveURL(drive.url());
});

test("Back leaves no confirmation behind and Forward cannot revive it", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "order.txt": "400" });
  await signIn();
  await page.goto(drive.url());
  await drivesNav(page).getByRole("link", { name: "Agents and devices" }).click();
  const signOut = popup(page).getByRole("button", { name: "Sign out here" });
  await signOut.click();
  await expect(dialog(page)).toHaveAccessibleName("Sign out of this browser?");
  await page.goBack();
  await expect(link(page, "order.txt")).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await page.goForward();
  await expect(signOut).toBeVisible();
  await expect(dialog(page)).toHaveCount(0);
});

test("a move behind Settings leaves the draft with the original file", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "order.txt": "400" });
  const { id, rev } = await drive.stat("order.txt");
  await signIn();
  await page.goto(drive.url("order.txt") + "?edit=1");
  const editor = page.getByRole("textbox", { name: /^Text of / });
  await editor.fill("400 with foil");
  await editor.press("Control+,");
  await expect(popup(page)).toBeVisible();
  await drive.commit([{ kind: "move", id, base: rev, to: "print.txt" }]);
  await drive.write("order.txt", "template");
  await expect(page.locator(".app").getByText("print.txt", { exact: true }).first()).toBeVisible();
  await close(page).click();
  await expect(page).toHaveURL(drive.url("print.txt") + "?edit=1");
  await expect(editor).toHaveValue("400 with foil");
  expect(await drive.read("order.txt")).toBe("template");
  expect(await drive.read("print.txt")).toBe("400");
});

test("the drive summary and connections show the same active grants", async ({ page, client, signIn }) => {
  const work = await client.drive();
  const target = await client.drive();
  await signIn();
  await page.route("**/v1/tokens", (route) => route.fulfill({ json: { tokens: [
    { id: "all", kind: "device", label: "Everywhere" },
    { id: "other", kind: "agent", label: "Other studio", grants: [{ drive: work.id }] },
    { id: "scoped", kind: "sandbox", label: "Bookkeeper", grants: [{ drive: target.id, folder: "Accounts" }] },
    { id: "multiple", kind: "agent", label: "Reviewer", grants: [{ drive: target.id }, { drive: work.id }] },
    { id: "expired", kind: "agent", label: "Old agent", expires: "2021-02-01T00:00:00Z" },
  ] } }));
  await page.goto(work.url());
  await gear(page).click();
  await manageDrive(page, target);
  const box = popup(page);
  const connections = box.getByRole("button", { name: /^Agents and devices/ });
  await expect(connections).toContainText("2 agents, 1 device");
  await connections.click();
  await expect(box.getByText("Bookkeeper", { exact: true })).toBeVisible();
  await expect(box.getByText("Reviewer", { exact: true })).toBeVisible();
  await expect(box.getByText("Everywhere", { exact: true })).toBeVisible();
  await expect(box.getByText("Other studio", { exact: true })).toHaveCount(0);
  await expect(box.getByText("1 expired")).toHaveCount(0);
  await box.getByRole("button", { name: "Show all" }).click();
  await expect(box.getByText("Other studio", { exact: true })).toBeVisible();
  await expect(box.getByText("1 expired")).toBeVisible();
  await box.getByRole("button", { name: "This drive only" }).click();
  await expect(box.getByText("Other studio", { exact: true })).toHaveCount(0);
  await box.getByRole("button", { name: "Back to " + target.name }).click();
  await expect(connections).toContainText("2 agents, 1 device");
  await close(page).click();
  await expect(page).toHaveURL(work.url());
});

test("file links distinguish people, drafts and the exact link after a name is reused", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 404 .*\/stat\?id=/);
  const current = await client.drive({ "proof.pdf": "still private" });
  const target = await client.drive({ "proof.pdf": "old proof" });
  const draft = await client.send("POST", target.base + "/drafts", { name: "Next edition" });
  const { id, rev } = await target.stat("proof.pdf");
  const draftLink = await client.send("POST", `/v1/drives/${draft.id}/links`, { id });
  const first = await client.send("POST", target.base + "/links", { id });
  await target.commit([{ kind: "delete", path: "proof.pdf", base: rev }]);
  await target.write("proof.pdf", "new proof");
  const second = await client.send("POST", target.base + "/links", { path: "proof.pdf" });
  await signIn();
  await page.goto(current.url());
  await gear(page).click();
  await manageDrive(page, target);
  const box = popup(page);
  const row = box.getByRole("button", { name: /^File links/ });
  await expect(box.getByRole("button", { name: /^People/ })).toContainText("Only you");
  await expect(row).toContainText("2 links");
  await row.click();
  await expect(box.getByText(/Links pause/)).toBeVisible();
  await expect(box.getByRole("button", { name: /^Stop link/ })).toHaveCount(2);
  const ref = `${first.id.slice(4, 8)}\u2011${first.id.slice(8, 12)}`.toUpperCase();
  const stop = box.getByRole("button", { name: "Stop link " + ref });
  await expect(box.getByRole("listitem").filter({ hasText: ref })).toContainText("Unavailable");
  await expect(box.getByText("· Unavailable")).toHaveCount(1);
  await stop.click();
  const confirm = page.getByRole("dialog", { name: "Stop this link?" });
  await expect(confirm).toContainText(ref);
  await page.keyboard.press("Escape");
  await expect(stop).toBeVisible();
  await expect(row).toContainText("2 links");
  await page.setViewportSize({ width: 640, height: 568 });
  expect(await box.getByRole("main").evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
  await stop.click();
  await confirm.getByRole("button", { name: "Stop link" }).click();
  await expect(row).toContainText("1 link");
  await expect(stop).toHaveCount(0);
  await expect(row).toBeFocused();
  expect((await client.send("GET", target.base + "/links")).links.map((item) => item.id).sort()).toEqual([second.id, draftLink.id].sort());
  expect(await current.read("proof.pdf")).toBe("still private");
  expect(await target.read("proof.pdf")).toBe("new proof");
  await client.send("DELETE", target.base + "/links/" + second.id);
  await page.evaluate(() => dispatchEvent(new Event("focus")));
  await expect(row).toContainText("None");
  await expect(box.getByText(/No file links/)).toBeVisible();
});

test("failed access summaries never suggest a drive is private", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "file.txt": "work" });
  await client.send("POST", drive.base + "/links", { path: "file.txt" });
  await signIn();
  await page.goto(drive.url());
  await gear(page).click();
  problems.allow(/status of 500 .*\/(links|tokens|members)$/);
  for (const path of [drive.base + "/links", drive.base + "/members", "/v1/tokens"]) {
    await page.route("**" + path, (route) => route.fulfill({ status: 500 }), { times: 1 });
  }
  await manageDrive(page, drive);
  const box = popup(page);
  await expect(box.getByText("Unavailable", { exact: true })).toHaveCount(3);
  await expect(box.getByText("Only you")).toHaveCount(0);
  await expect(box.getByText("None", { exact: true })).toHaveCount(0);
  await expect(box.getByRole("button", { name: "Rename drive" })).toHaveCount(0);
  await box.getByRole("button", { name: /^File links/ }).click();
  await box.getByRole("button", { name: "Try again" }).first().click();
  await expect(box.getByRole("button", { name: /^File links/ })).toContainText("1 link");
  await box.getByRole("button", { name: "Try again" }).click();
  await expect(box.getByRole("button", { name: "Rename drive" })).toBeVisible();
  await page.evaluate(() => dispatchEvent(new Event("focus")));
  await expect(box.getByText("Unavailable", { exact: true })).toHaveCount(0);
});

test("the Mac menu keeps the active edit while managing a different drive", async ({ page, client, signIn }) => {
  const current = await client.drive({ "draft.txt": "Original" });
  const other = await client.drive();
  await signIn();
  await page.addInitScript(() => {
    window.webkit = { messageHandlers: { bonito: { postMessage() {} } } };
  });
  const url = current.url("draft.txt") + "?edit=1";
  await page.goto(url);
  const editor = page.getByRole("textbox", { name: "Text of draft.txt" });
  await editor.fill("Unsaved");
  const command = (path) => page.evaluate((detail) => dispatchEvent(new CustomEvent("bonito-settings", { detail, cancelable: true })), path);
  expect(await command("/settings/" + current.id)).toBe(false);
  await expect(section(page, "My profile")).toHaveAttribute("aria-current", "page");
  await close(page).click();
  await expect(editor).toBeFocused();
  expect(await command("/people/" + other.id)).toBe(false);
  await expect(popup(page).getByRole("heading", { name: other.name + " Only you" })).toBeVisible();
  await popup(page).getByRole("button", { name: "Invite someone" }).click();
  expect(await command("/settings/" + current.id)).toBe(false);
  await expect(dialog(page)).toHaveAccessibleName("Invite someone to " + other.name);
  await page.keyboard.press("Escape");
  await close(page).click();
  await expect(editor).toBeFocused();
  expect(await command("/access/" + other.id)).toBe(false);
  await expect(popup(page).getByRole("heading", { name: "Folder rules for " + other.name })).toBeVisible();
  await close(page).click();
  await expect(page).toHaveURL(url);
  await expect(editor).toHaveValue("Unsaved");
  expect(await current.read("draft.txt")).toBe("Original");
});
