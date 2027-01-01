import { dialog, drivesNav, expect, link, row, test, toast } from "./helpers.js";

const content = (text) => ({ size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") });

/** The focus is on something, and it shows. */
async function focused(page) {
  await expect.poll(() => page.evaluate(() => {
    const el = document.activeElement;
    if (!el || el === document.body) return "the focus is on nothing";
    // A row shows it with an inner shadow, and the list itself by what is selected in it.
    const ringed = (node) => node && (getComputedStyle(node).outlineStyle !== "none" || (node.matches(".row") && getComputedStyle(node).boxShadow !== "none") || node.matches(".list"));
    const menu = el.matches("[role^=menuitem]") && el.matches(":focus");
    return ringed(el) || menu || ringed(el.closest(".search")) ? "shown" : `nothing shows on ${el.outerHTML.slice(0, 100)}`;
  })).toBe("shown");
}

/** Presses Tab until `target` has the focus. */
async function tabTo(page, target) {
  // Safari moves to links and buttons with Option and Tab.
  const key = page.context().browser().browserType().name() === "webkit" ? "Alt+Tab" : "Tab";
  await expect(target).toBeVisible();
  for (let i = 0; i < 200; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return focused(page);
    await page.keyboard.press(key);
  }
  throw new Error(`Tab never reached ${target}`);
}

async function press(page, target, key = "Enter") {
  await tabTo(page, target);
  await page.keyboard.press(key);
}

const button = (scope, name) => scope.getByRole("button", { name, exact: typeof name === "string" });
/** Tabs into the list, then finds a row by typing its name. */
async function pick(page, name) {
  const list = page.getByRole("grid");
  await expect(link(page, name)).toBeVisible();
  if (!(await list.evaluate((el) => el.contains(document.activeElement)))) await tabTo(page, list.locator("[role=row][tabindex='0']"));
  await page.keyboard.type(name);
  await expect(row(page, name)).toHaveAttribute("aria-selected", "true");
  await focused(page);
}

async function open(page, name) {
  await pick(page, name);
  await page.keyboard.press("Enter");
}

const nav = (page, name) => drivesNav(page).getByRole("link", { name });

test("going back cancels the file lookup while the folder is usable again", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "note.txt": "Saved words" });
  await signIn();
  await page.goto(drive.url());
  // A file can open from the folder listing while its metadata is in flight.
  await page.evaluate((path) => {
    const { fetch } = window;
    window.fetch = (...args) => {
      if (!String(args[0]?.url ?? args[0]).endsWith(path)) return fetch(...args);
      window.lookup = "pending";
      return new Promise((_, reject) => {
        args[1]?.signal?.addEventListener("abort", () => {
          window.lookup = "canceled";
          reject(args[1].signal.reason);
        }, { once: true });
      });
    };
  }, drive.base + "/stat?path=note.txt");
  await open(page, "note.txt");
  await expect(page.getByText("Saved words")).toBeVisible();
  await expect.poll(() => page.evaluate(() => window.lookup)).toBe("pending");
  await page.keyboard.press("Escape");
  await expect(link(page, "note.txt")).toBeVisible();
  await expect.poll(() => page.evaluate(() => window.lookup)).toBe("canceled");
});

test("files: open, go back, rename, move, delete and undo, restore a version", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "docs/note.txt": "first\n", "other/": "" });
  await drive.write("docs/note.txt", "second\n");
  await signIn();
  await page.goto(drive.url());
  await open(page, "docs");
  await expect(link(page, "note.txt")).toBeVisible();
  await focused(page);
  await open(page, "note.txt");
  await expect(page).toHaveURL(drive.url("docs/note.txt"));
  await expect(page.getByText("second")).toBeVisible();
  await focused(page);
  await page.keyboard.press("Escape");
  await expect(link(page, "note.txt")).toBeVisible();
  await focused(page);

  await pick(page, "note.txt");
  await page.keyboard.press("F2");
  await focused(page);
  await page.keyboard.type("memo");
  await page.keyboard.press("Enter");
  await expect(link(page, "memo.txt")).toBeVisible();
  await focused(page);

  await pick(page, "memo.txt");
  await page.keyboard.press("Shift+F10");
  // The key must reach the menu, not the row it opened from.
  await expect(page.getByRole("menu").locator(":focus")).toHaveCount(1);
  await focused(page);
  await page.keyboard.press("m");
  await page.keyboard.press("Enter");
  await expect(dialog(page)).toBeVisible();
  await focused(page);
  await press(page, button(dialog(page).getByRole("navigation"), drive.name));
  await press(page, button(dialog(page), "other"));
  await press(page, button(dialog(page), "Move here"));
  await expect(dialog(page)).toHaveCount(0);
  await expect(link(page, "memo.txt")).toHaveCount(0);
  await focused(page);
  expect(await drive.paths()).toContain("other/memo.txt");

  await page.goto(drive.url("other"));
  await pick(page, "memo.txt");
  await expect(page.locator(".split-detail .src")).toHaveText("second");
  await page.keyboard.press("Delete");
  await expect(toast(page, "to the trash")).toBeVisible();
  await focused(page);
  await press(page, button(toast(page, "to the trash"), "Undo"));
  await expect(link(page, "memo.txt")).toBeVisible();
  await focused(page);

  await open(page, "memo.txt");
  await expect(page).toHaveURL(drive.url("other/memo.txt"));
  await expect(page.getByText("second")).toBeVisible();
  await press(page, button(page, "More actions"));
  await expect(page.getByRole("menu").locator(":focus")).toHaveCount(1);
  await page.keyboard.press("h");
  await expect(page.getByRole("menuitem", { name: "History", exact: true })).toBeFocused();
  await focused(page);
  await page.keyboard.press("Enter");
  const history = page.getByRole("complementary", { name: "History" });
  await press(page, history.getByRole("listitem").filter({ hasText: "Added" }).getByRole("button"));
  await press(page, button(page, "Restore this version"));
  await expect(toast(page, "Restored the version")).toBeVisible();
  await focused(page);
  expect(await drive.read("other/memo.txt")).toBe("first\n");
});

test("approve a held delete, and settle a second version", async ({ page, client, signIn }) => {
  const drive = await client.drive(Object.fromEntries([["plan.md", "first\n"], ...Array.from({ length: 60 }, (_, i) => [`old/${i}.txt`, `${i}`])]));
  const { rev } = await drive.stat("plan.md");
  await drive.write("plan.md", "kept\n");
  await drive.commit([{ kind: "put", path: "plan.md", base: rev, on_conflict: "copy", content: content("other\n") }]);
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const { entries } = await client.send("GET", `${drive.base}/entries?folder=old&limit=1000`);
  await expect(new client.constructor({ url: client.url, token: secret }).send("POST", `${drive.base}/commits`,
    { key: crypto.randomUUID(), ops: entries.map(({ id, rev }) => ({ kind: "delete", id, base: rev })) })).rejects.toThrow(/held/);
  await signIn();
  await page.goto(drive.url());
  await press(page, nav(page, /^Needs you/));
  await focused(page);
  await press(page, button(page, "Delete them"));
  await expect(toast(page, "Deleted.")).toBeVisible();
  await focused(page);

  await page.goto(drive.url("", "conflicts"));
  await press(page, button(page, "Keep version 2"));
  await expect(toast(page, "now has version 2")).toBeVisible();
  await focused(page);
  await press(page, button(toast(page, "now has version 2"), "Undo"));
  await expect(toast(page, "Undone.")).toBeVisible();
  await focused(page);
});

test("invite, connect an agent, remove a token, empty the trash by one", async ({ page, client, signIn, problems }) => {
  // A deletion has no content of its own, which the console is told before it asks for the version before.
  problems.allow(/status of 404 .*\/manifest/);
  const drive = await client.drive({ "a.txt": "a" });
  const { id, rev } = await drive.stat("a.txt");
  await drive.commit([{ kind: "delete", id, path: "a.txt", base: rev }]);
  await signIn();
  await page.goto(drive.url("", "people"));
  await press(page, button(page, "Invite someone"));
  await expect(dialog(page)).toBeVisible();
  await focused(page);
  await press(page, button(dialog(page), "Make link"));
  await expect(dialog(page).getByRole("group", { name: "Invite link" })).toBeVisible();
  await focused(page);
  await press(page, button(dialog(page), "Done"));
  await focused(page);
  await press(page, button(page, /^Cancel the editor invite/));
  await expect(toast(page, "Invite cancelled")).toBeVisible();
  await focused(page);

  await press(page, page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "Agents and devices" }));
  await focused(page);
  const agents = page.getByRole("list", { name: "Agents" });
  await expect(button(page, "Connect an agent")).toBeVisible();
  await expect(page.locator(".loading")).toHaveCount(0);
  const before = await agents.getByRole("listitem").count();
  await press(page, button(page, "Connect an agent"));
  await expect(dialog(page)).toBeVisible();
  await focused(page);
  await press(page, button(dialog(page), "Continue"));
  await expect(dialog(page).getByRole("group", { name: "Command" })).toBeVisible();
  await focused(page);
  await press(page, button(dialog(page), "Done"));
  await focused(page);
  await expect(agents.getByRole("listitem")).toHaveCount(before + 1);
  await press(page, agents.getByRole("button", { name: /^Remove / }).first());
  await focused(page);
  await press(page, button(dialog(page), "Remove"));
  await expect(dialog(page)).toHaveCount(0);
  await expect(agents.getByRole("listitem")).toHaveCount(before);
  await focused(page);

  await press(page, button(page, "Close Settings"));
  await press(page, nav(page, "Trash"));
  await focused(page);
  await tabTo(page, page.getByRole("grid").getByRole("row").filter({ hasText: "a.txt" }));
  await page.keyboard.press("ArrowDown");
  await press(page, button(page, "Put back"));
  await expect(toast(page, "Put back a.txt.")).toBeVisible();
  await focused(page);
});

/** Controls a screen reader would read as their role and nothing else. */
async function unnamed(page) {
  const tree = await page.locator("body").ariaSnapshot();
  return tree.split("\n").filter((line) => /^\s*- '?(button|link|textbox|searchbox|combobox|listbox|checkbox|radio|menuitem|menuitemradio|slider|switch|spinbutton)(:| \[[^\]]*\])*'?:?\s*$/.test(line));
}

test("every control on every page has a name", async ({ page, client, server, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  await signIn();
  const found = [];
  const look = async (where) => {
    await expect(page.locator(".loading")).toHaveCount(0);
    found.push(...(await unnamed(page)).map((line) => `${where}: ${line.trim()}`));
  };
  for (const path of ["files", "files/Plan/Roadmap.md", "files/Surveys/2026/readings.csv", "search?q=station", "activity", "trash", "conflicts", "people", "access", "settings", "settings/drives", "settings/preferences", "settings/shortcuts"]) {
    const [view, ...rest] = path.split("/");
    const [name, query] = view.split("?");
    await page.goto(`${server.url}/${name}/${id}${rest.length ? `/${rest.join("/")}` : ""}${query ? `?${query}` : ""}`);
    await expect(page.locator("main > *").first()).toBeVisible();
    await look(path);
  }
  for (const [path, opener] of [["people", "Invite someone"], ["access", "Connect an agent"], ["access", "Sign in another browser"]]) {
    await page.goto(`${server.url}/${path}/${id}`);
    await page.getByRole("button", { name: opener }).click();
    await expect(dialog(page)).toBeVisible();
    await look(opener);
  }
  await page.goto(`${server.url}/device`);
  await look("device");
  expect(found).toEqual([]);
});

test("an empty drive opens without a line around it, until a key is pressed", async ({ page, client, signIn }) => {
  const drive = await client.drive({});
  await signIn();
  await page.goto(drive.url());
  await expect(page.getByText("This drive is empty")).toBeVisible();
  const area = page.locator("section.folder");
  await expect(area).toBeFocused();
  await expect(area).toHaveCSS("outline-style", "none");
  await page.keyboard.press("ArrowDown");
  await expect(area).toBeFocused();
  await focused(page);
});
