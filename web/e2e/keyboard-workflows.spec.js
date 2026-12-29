import { Client, Drive, dialog, expect, forgive, rename, row, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

const button = (scope, name) => scope.getByRole("button", { name, exact: true });
// Safari uses Option-Tab to include links and buttons.
const tab = (page) => page.context().browser().browserType().name() === "webkit" ? "Alt+Tab" : "Tab";

async function tabTo(page, target, backwards = false) {
  await expect(target).toBeVisible();
  const key = backwards ? `Shift+${tab(page)}` : tab(page);
  const focused = target.and(page.locator(":focus"));
  for (let i = 0; i < 40 && !await focused.count(); i++) await page.keyboard.press(key);
  await expect(target).toBeFocused();
}

async function next(page, target) {
  await page.keyboard.press(tab(page));
  await expect(target).toBeFocused();
}

async function files(page, signIn, drive) {
  await signIn();
  await page.goto(drive.url());
  await expect(page.getByRole("grid", { name: "Files" })).toBeFocused();
}

async function folderAction(page, key, name) {
  await page.keyboard.press("Shift+F10");
  await expect(page.getByRole("menu").locator(":focus")).toHaveCount(1);
  await page.keyboard.press(key);
  await expect(page.getByRole("menuitem", { name, exact: true })).toBeFocused();
  await page.keyboard.press("Enter");
}

test("Escape from a file returns to its row in a folder search", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Surveys/Reef survey.txt": "North shore", "Surveys/West reef.txt": "West shore", "Reef.txt": "Outside" });
  await files(page, signIn, drive);
  await page.keyboard.press("ArrowDown");
  await expect(row(page, "Surveys")).toBeFocused();
  await folderAction(page, "s", "Search this folder");
  await expect(page.getByRole("searchbox", { name: "Search in Surveys" })).toBeFocused();
  await page.keyboard.type("reef");
  await expect(page.getByText("2 names, 0 files with matching text")).toBeAttached();
  const west = row(page, "West reef.txt");
  await page.keyboard.press("ArrowDown");
  await expect(page.getByRole("grid", { name: "Results" })).toBeFocused();
  await page.keyboard.press("End");
  await expect(west).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(drive.url("Surveys/West reef.txt"));
  await expect(page.getByText("West shore")).toBeVisible();

  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(drive.url("Surveys", "search") + "?q=reef");
  await expect(west).toHaveAttribute("aria-selected", "true");
  await expect(west).toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(row(page, "Reef survey.txt")).toBeFocused();
});

const plans = Object.fromEntries(Array.from({ length: 80 }, (_, i) => [`Plan ${i}.txt`, `Notes for plan ${i}`]));

async function openRenamed(page, drive, name, index) {
  const renamed = row(page, name);
  await expect(renamed).toHaveAttribute("aria-selected", "true");
  await expect(renamed).toBeInViewport({ ratio: 0.9 });
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(drive.url(name));
  await expect(page.getByRole("region", { name: "Source" })).toContainText(`Notes for plan ${index}`);
}

async function holdRenameReply(page, drive) {
  const reply = Promise.withResolvers();
  await page.route(`**${drive.base}/commits`, async (route) => {
    const response = await route.fetch();
    await reply.promise;
    await route.fulfill({ response });
  }, { times: 1 });
  return reply.resolve;
}

test("F2 before the first arrow key follows the file even if the list updates before the reply", async ({ page, client, signIn }) => {
  const drive = await client.drive(plans);
  await files(page, signIn, drive);
  await page.keyboard.press("F2");
  await expect(rename(page)).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("grid")).toBeFocused();
  await expect(page.getByRole("row", { selected: true })).toHaveCount(0);

  const release = await holdRenameReply(page, drive);
  try {
    await page.keyboard.press("F2");
    await expect(rename(page)).toBeFocused();
    await expect(rename(page)).toHaveValue("Plan 0.txt");
    await page.keyboard.type("Year");
    await page.keyboard.press("Enter");
    await expect(rename(page)).toHaveAccessibleName("New name for Year.txt");
    await expect(rename(page)).toBeFocused();
    await expect(rename(page)).toBeInViewport();
  } finally {
    release();
  }
  await openRenamed(page, drive, "Year.txt", 0);
});

async function holdChanges(page, drive) {
  const changes = Promise.withResolvers();
  await page.route(`**${drive.base}/changes?*`, async (route) => {
    await changes.promise;
    await route.continue();
  });
  return changes.resolve;
}

test("Enter after F2 opens the saved file before the list catches up", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "agenda.txt": "original", "budget.txt": "other" });
  await files(page, signIn, drive);
  const release = await holdChanges(page, drive);
  try {
    await page.keyboard.press("F2");
    await expect(rename(page)).toBeFocused();
    await page.keyboard.type("year");
    await page.keyboard.press("Enter");
    await expect(rename(page)).toHaveCount(0);
    await drive.write("agenda.txt", "replacement");
    await expect(row(page, "agenda.txt")).toBeVisible();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(drive.url("year.txt"));
    await expect(page.getByRole("region", { name: "Source" })).toContainText("original");
  } finally {
    release();
  }
});

test("renaming the last file to sort first follows it when the list catches up", async ({ page, client, signIn }) => {
  const drive = await client.drive(plans);
  const release = await holdChanges(page, drive);
  try {
    await files(page, signIn, drive);
    await page.keyboard.press("End");
    await expect(row(page, "Plan 79.txt")).toBeFocused();
    await page.keyboard.press("F2");
    await expect(rename(page)).toBeFocused();
    await page.keyboard.type("Agenda");
    await page.keyboard.press("Enter");
    await expect(rename(page)).toHaveCount(0);
    await expect(row(page, "Plan 79.txt")).toBeInViewport();
  } finally {
    release();
  }
  await openRenamed(page, drive, "Agenda.txt", 79);
});

test("a late rename reply leaves the keyboard in Search", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "original", "other.txt": "keep" });
  await files(page, signIn, drive);
  await page.keyboard.press("End");
  await expect(row(page, "plan.txt")).toBeFocused();
  const search = page.getByRole("searchbox", { name: "Search this drive" });
  const release = await holdRenameReply(page, drive);
  try {
    await page.keyboard.press("F2");
    await expect(rename(page)).toBeFocused();
    await page.keyboard.type("weekly");
    await page.keyboard.press("Enter");
    await expect(rename(page)).toHaveAccessibleName("New name for weekly.txt");
    await next(page, page.getByRole("separator", { name: "Width of the list" }));
    await page.keyboard.press("ControlOrMeta+k");
    await expect(search).toBeFocused();
  } finally {
    release();
  }
  await expect(row(page, "weekly.txt")).toBeVisible();
  await expect(search).toBeFocused();
  await page.keyboard.type("other");
  await expect(search).toHaveValue("other");
  await expect(row(page, "other.txt")).toBeVisible();
});

test("Enter in the folder filter skips the disabled source and moves to the only destination", async ({ page, client, signIn }) => {
  const folders = { "April/notes.txt": "field notes", "April archive/": "" };
  for (let i = 1; i <= 6; i++) folders[`Project ${i}/`] = "";
  const drive = await client.drive(folders);
  await files(page, signIn, drive);

  // Let the move reach the server before the preview, then deliver the change feed.
  const sample = (url) => url.pathname === drive.base + "/entries" && url.searchParams.get("folder") === "April";
  const moved = page.waitForResponse(client.url + drive.base + "/commits");
  const preview = page.waitForResponse((response) => sample(new URL(response.url())));
  await page.route(sample, async (route) => { await moved; await route.continue(); });
  await page.route(`**${drive.base}/changes?*`, async (route) => { await preview; await route.continue(); });
  await page.keyboard.press("Home");
  await expect(row(page, "April")).toBeFocused();
  await folderAction(page, "m", "Move to…");

  const picker = dialog(page);
  await tabTo(page, picker.getByRole("searchbox", { name: "Filter folders" }));
  await page.keyboard.type("april");
  const choices = picker.getByRole("group", { name: "Subfolders" });
  await expect(choices.getByRole("button")).toHaveCount(2);
  await expect(button(choices, "April")).toBeDisabled();
  await expect(button(choices, "April archive")).toBeEnabled();
  await page.keyboard.press("Enter");
  const path = picker.getByRole("navigation", { name: "Folder" });
  await expect(path).toBeFocused();
  await expect(path).toContainText("April archive");
  const move = button(picker, "Move here");
  await expect(move).toBeEnabled();
  await tabTo(page, move);
  await page.keyboard.press("Enter");
  expect((await moved).status()).toBe(200);
  expect((await preview).status()).toBe(200);
  await expect(picker).toHaveCount(0);
  await expect(row(page, "April")).toHaveCount(0);
  await expect(row(page, "April archive")).toBeFocused();
  expect(await drive.read("April archive/April/notes.txt")).toBe("field notes");
});

test("a fresh folder listing can be ahead of the change feed after a move", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "May/Plans/notes.txt": "field notes" });
  await files(page, signIn, drive);
  const release = await holdChanges(page, drive);
  try {
    const { id, rev } = await drive.stat("May");
    await drive.commit([{ kind: "move", id, base: rev, to: "June" }]);
    await page.keyboard.press("ControlOrMeta+k");
    await page.keyboard.type("June");
    await expect(row(page, "June")).toBeVisible();
    await page.keyboard.press("ArrowDown");
    await expect(page.getByRole("grid", { name: "Results" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(drive.url("June"));
    await expect(page.getByRole("grid", { name: "Files" })).toBeFocused();
    await page.keyboard.press("Home");
    await expect(row(page, "Plans")).toBeFocused();
    await expect(page.getByRole("heading", { name: "Plans", exact: true })).toBeVisible();
    await expect(page.getByRole("link", { name: "notes.txt", exact: true })).toBeVisible();
  } finally {
    release();
  }
});

test("Shift and the arrows shrink a range and extend it past its starting row", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.txt": "a", "b.txt": "b", "c.txt": "c", "d.txt": "d" });
  await files(page, signIn, drive);
  const selected = page.getByRole("grid").getByRole("row", { selected: true }).getByRole("link");
  const move = async (key, active, names) => {
    await page.keyboard.press(key);
    await expect(row(page, active)).toBeFocused();
    await expect(selected).toHaveText(names);
  };
  await move("ArrowDown", "a.txt", ["a.txt"]);
  await move("ArrowDown", "b.txt", ["b.txt"]);
  await move("Shift+ArrowDown", "c.txt", ["b.txt", "c.txt"]);
  await move("Shift+ArrowDown", "d.txt", ["b.txt", "c.txt", "d.txt"]);
  await move("Shift+ArrowUp", "c.txt", ["b.txt", "c.txt"]);
  await move("Shift+ArrowUp", "b.txt", ["b.txt"]);
  await move("Shift+ArrowUp", "a.txt", ["a.txt", "b.txt"]);
});

test("canceling a folder deletion keeps the selection and confirming focuses its successor", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Archive/": "", "Drafts/outline.txt": "Draft", "Projects/": "" });
  await files(page, signIn, drive);
  await page.keyboard.press("d");
  const drafts = row(page, "Drafts");
  await expect(drafts).toBeFocused();
  await expect(page.getByRole("heading", { name: "Drafts", exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "outline.txt", exact: true })).toBeVisible();

  const cancel = button(dialog(page), "Cancel");
  await page.keyboard.press("Delete");
  await expect(dialog(page)).toHaveAccessibleName("Move Drafts to the trash?");
  await expect(cancel).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(drafts).toBeFocused();
  await expect(drafts).toHaveAttribute("aria-selected", "true");
  expect(await drive.read("Drafts/outline.txt")).toBe("Draft");

  await page.keyboard.press("Delete");
  await expect(cancel).toBeFocused();
  await next(page, button(dialog(page), "Move to trash"));
  await page.keyboard.press("Enter");
  await expect(toast(page, "Moved Drafts to the trash.")).toBeVisible();
  await expect(row(page, "Projects")).toBeFocused();
  await expect(row(page, "Projects")).toHaveAttribute("aria-selected", "false");
  expect(await drive.paths()).toEqual(["Archive/", "Projects/"]);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(drive.url("Projects"));
});

test("putting back the last two Trash rows focuses the preceding row", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "agenda.txt": "A", "budget.txt": "B", "notes.txt": "N", "plan.txt": "P" });
  const { entries } = await client.send("GET", drive.base + "/entries");
  await drive.commit(entries.map(({ id, rev }) => ({ kind: "delete", id, base: rev })));
  await page.setViewportSize({ width: 640, height: 720 });
  await signIn();
  await page.goto(drive.url("", "trash"));
  const grid = page.getByRole("grid", { name: "Deleted files and folders" });
  const rows = grid.getByRole("row").filter({ hasText: /\.txt/ });
  const selected = grid.getByRole("row", { selected: true });
  const putBack = page.getByRole("menuitem", { name: "Put back", exact: true });
  await expect(rows).toHaveCount(4);
  await tabTo(page, rows.filter({ hasText: "agenda.txt" }));
  await page.keyboard.press("End");
  await expect(rows.filter({ hasText: "plan.txt" })).toBeFocused();
  await expect(page.locator(".file-body .code")).toHaveText("P");
  await page.keyboard.press("Shift+ArrowUp");
  await expect(selected).toHaveText([/notes\.txt/, /plan\.txt/]);
  await page.keyboard.press("Shift+F10");
  await expect(putBack).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(rows.filter({ hasText: "notes.txt" })).toBeFocused();
  await expect(selected).toHaveCount(2);
  await page.keyboard.press("Shift+F10");
  await expect(putBack).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(toast(page, "Put back 2 items.")).toBeVisible();
  await expect(rows).toHaveText([/agenda\.txt/, /budget\.txt/]);
  await expect(selected).toHaveCount(0);
  await expect(rows.filter({ hasText: "budget.txt" })).toBeFocused();
  expect(await drive.paths()).toEqual(["notes.txt", "plan.txt"]);
});

test("allowing a held edit by keyboard returns to the empty list", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "July\n" });
  const { rev } = await client.send("GET", drive.base + "/rules");
  await client.send("PUT", drive.base + "/rules", { rev, rules: [{ id: "own", name: "Review plans", where: ["**"], effect: "hold" }] });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Planner", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const agent = new Drive(new Client({ url: client.url, token: secret }), drive.id, drive.name);
  await expect(agent.write("plan.txt", "August\n")).rejects.toThrow(/held/);

  await page.setViewportSize({ width: 640, height: 760 });
  await signIn();
  const holds = client.url + drive.base + "/holds/";
  const answers = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && r.url().startsWith(holds)) answers.push(r.postDataJSON());
  });
  const review = page.waitForResponse((r) => r.request().method() === "GET" && r.url().startsWith(holds));
  await page.goto(drive.url("", "needs"));
  const { mark } = await (await review).json();
  await expect(page.getByRole("region", { name: "Changed plan.txt" })).toContainText("August");
  await tabTo(page, page.getByRole("row").filter({ hasText: "plan.txt" }));
  await tabTo(page, button(page, "Refuse"));
  await next(page, button(page, "Allow"));
  await expect(button(page, "Allow")).toBeInViewport({ ratio: 1 });
  expect(await drive.read("plan.txt")).toBe("July\n");

  expect(answers).toEqual([]);
  await page.keyboard.press("Space");
  await expect(toast(page, "Allowed.")).toBeVisible();
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  await expect(page.getByRole("main")).toBeFocused();
  await tabTo(page, page.getByRole("link", { name: "Files", exact: true }));
  expect(answers).toEqual([{ approve: true, mark }]);
  expect(await drive.read("plan.txt")).toBe("August\n");
});

test("accepting part of a draft keeps focus on the excluded change as the refresh offer arrives", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const { id, name } = await client.send("POST", drive.base + "/drafts", { name: "Field trip" });
  const draft = new Drive(client, id, name);
  await draft.write("agenda.txt", "Meet at nine.\n");
  await draft.write("budget.txt", "Awaiting quotes.\n");
  await draft.write("map.txt", "North gate.\n");
  await signIn();
  await page.goto(drive.url("", "needs"));
  const review = page.getByRole("region", { name: "Review of Field trip" });
  const choose = review.getByRole("checkbox", { name: "Choose budget.txt" });
  const budget = review.getByRole("region", { name: "New budget.txt" });
  await expect(review).toBeFocused();
  await expect(budget).toContainText("Awaiting quotes.");
  await tabTo(page, choose);
  await page.keyboard.press("Space");
  await expect(choose).not.toBeChecked();
  await tabTo(page, button(review, "Accept 2"), true);
  await page.keyboard.press("Enter");
  await expect(toast(page, "2 changes accepted.")).toBeVisible();
  const toggle = budget.getByRole("button");
  await expect(toggle).toBeFocused();
  const refresh = button(review, "Show the new one");
  await expect(refresh).toBeVisible();
  await expect(toggle).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await tabTo(page, refresh, true);
  await page.keyboard.press("Enter");
  await expect(review).toBeFocused();
  await expect(review.getByText("0 of 1 chosen")).toBeVisible();
  await expect(choose).not.toBeChecked();
  await expect(button(review, "Accept 0")).toBeDisabled();
  expect(await drive.paths()).toEqual(["agenda.txt", "map.txt"]);
  const pending = await client.send("GET", draft.base + "/review");
  expect(pending.changed.map(({ entry }) => entry.path)).toEqual(["budget.txt"]);
});

test("a change to the other version interrupts a focused conflict decision", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Monday\n" });
  const { rev } = await drive.stat("plan.txt");
  await drive.write("plan.txt", "Tuesday\n");
  const { outcome, copy } = await client.send("PUT", `${drive.base}/files/plan.txt?base=${rev}&on_conflict=copy`, "Wednesday\n");
  expect(outcome).toBe("copied");
  await signIn();
  await page.goto(drive.url("", "needs"));
  const main = page.getByRole("main");
  await expect(main.locator(".line.add .src")).toHaveText("Wednesday");
  await tabTo(page, button(main, "Keep version 1"));
  const { entry } = await drive.write(copy.path, "Friday\n");
  await expect(main.getByText(/changed while you were looking/)).toBeVisible();
  await expect(main.getByRole("group", { name: "Which to keep" })).toHaveCount(0);
  await expect(main).toBeFocused();

  // A keystroke intended for the old decision must not discard Friday's changes.
  await page.keyboard.press("Enter");
  await tabTo(page, button(main, "Compare again"));
  await page.keyboard.press("Enter");
  await expect(main.locator(".line.del .src")).toHaveText("Tuesday");
  await expect(main.locator(".line.add .src")).toHaveText("Friday");
  await expect(main).toBeFocused();
  expect((await client.send("GET", drive.base)).seq).toBe(entry.rev);
  await tabTo(page, button(main, "Keep both"));
  await page.keyboard.press("Space");
  await expect(main.getByRole("heading", { name: "Nothing needs you" })).toBeVisible();
  await expect(main).toBeFocused();
  expect(await drive.paths()).toEqual(["plan 2.txt", "plan.txt"]);
  expect(await drive.read("plan.txt")).toBe("Tuesday\n");
  expect(await drive.read("plan 2.txt")).toBe("Friday\n");
});

test("signing in with a token gives the requested folder the next keystroke", async ({ page, client, problems }) => {
  const drive = await client.drive({ "Plans/agenda.md": "# Team agenda" });
  await page.goto(drive.url("Plans"));
  const useToken = button(page, "Use a token instead");
  await expect(useToken).toBeVisible();
  await next(page, useToken);
  await page.keyboard.press("Enter");
  await expect(page.getByLabel("Token", { exact: true })).toBeFocused();
  await page.keyboard.type(client.token);
  await next(page, button(page, "Sign in"));
  await page.keyboard.press("Enter");
  await expect(page.getByRole("grid")).toBeFocused();
  forgive(problems);
  await expect(page).toHaveURL(drive.url("Plans"));
  await page.keyboard.press("ArrowDown");
  await expect(row(page, "agenda.md")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(drive.url("Plans/agenda.md"));
  await expect(page.getByRole("heading", { name: "Team agenda" })).toBeVisible();
});

test("Activity keeps focus on one save through cancel, Undo and bringing it back", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "agenda.txt": "Keep this" });
  await drive.write("minutes.txt", "First draft");
  const { rev } = await drive.stat("minutes.txt");
  await signIn();
  await page.goto(drive.url("", "activity"));
  await tabTo(page, page.getByText("Undo a single save", { exact: true }));
  await page.keyboard.press("Space");
  const save = button(page, `Undo only: Added minutes.txt, commit ${rev}`);
  await tabTo(page, save);

  const preview = dialog(page);
  const review = async () => {
    await page.keyboard.press("Enter");
    await expect(preview.getByRole("list", { name: "Will go to the trash" }).getByRole("listitem")).toHaveText(["minutes.txt"]);
    await expect(preview.locator(":focus")).toHaveCount(1);
    await tabTo(page, button(preview, "Undo"));
  };
  await review();
  await page.keyboard.press("Escape");
  await expect(preview).toHaveCount(0);
  await expect(save).toBeFocused();
  expect(await drive.paths()).toEqual(["agenda.txt", "minutes.txt"]);

  await review();
  await page.keyboard.press("Enter");
  await expect(toast(page, "Undone.")).toBeVisible();
  await expect(save).toBeFocused();
  expect(await drive.paths()).toEqual(["agenda.txt"]);
  await page.keyboard.press("ControlOrMeta+z");
  await expect(toast(page, "Brought back.")).toBeVisible();
  await expect(save).toBeFocused();
  expect(await drive.read("minutes.txt")).toBe("First draft");
  expect(await drive.read("agenda.txt")).toBe("Keep this");
});

test("closing side-by-side History returns to More actions and keeps the chosen version", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.md": "# Monday" });
  const { rev } = await drive.stat("plan.md");
  await drive.write("plan.md", "# Friday");
  await signIn();
  await page.goto(drive.url("plan.md"));
  await expect(page.getByRole("heading", { name: "Friday" })).toBeVisible();
  const more = button(page, "More actions");
  await tabTo(page, more);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("menu", { name: "File actions" })).toBeVisible();
  await page.keyboard.press("h");
  await expect(page.getByRole("menuitem", { name: "History", exact: true })).toBeFocused();
  await page.keyboard.press("Enter");

  const history = page.getByRole("complementary", { name: "History" });
  const close = button(history, "Close the history");
  const versions = history.getByRole("listitem").getByRole("button");
  await expect(versions).toHaveCount(2);
  await next(page, close);
  await next(page, versions.first());
  await next(page, versions.last());
  await page.keyboard.press("Enter");
  await expect(versions.last()).toHaveAttribute("aria-current", "true");
  await expect(page.getByRole("heading", { name: "Monday" })).toBeVisible();

  await tabTo(page, close, true);
  await page.keyboard.press("Enter");
  await expect(history).toHaveCount(0);
  await expect(page).toHaveURL(`${drive.url("plan.md")}?v=${rev}`);
  await expect(more).toBeFocused();
  await next(page, button(page, "Back to now"));
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Friday" })).toBeVisible();
  await expect(page).toHaveURL(drive.url("plan.md"));
  expect(await drive.read("plan.md")).toBe("# Friday");
});
