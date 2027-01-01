import { dialog, expect, test } from "./helpers.js";

test.use({ seed: "empty", viewport: { width: 640, height: 400 } });

// Only the reachability read and the explicit reconnect are simulated.
// Keep the drive on loopback and never change the real server's listeners.
async function relay(page, sharing) {
  const writes = [];
  let connected = false;
  await page.route("**/v1/server", (route) => {
    if (route.request().method() === "POST") {
      writes.push(route.request().postDataJSON());
      sharing = true;
    }
    return route.fulfill({ json: {
      relay: true, share: sharing, relay_connected: connected,
      url: connected ? "https://relay.example:4500" : "http://127.0.0.1:7420",
    } });
  });
  return { writes, connect: () => { connected = true; } };
}

test("turning a relay back on requires confirmation and preserves invitation choices through recovery", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  await signIn();
  const state = await relay(page, false);
  await page.goto(drive.url("", "people"));
  await page.getByRole("button", { name: "Invite someone" }).click();
  const box = dialog(page);
  const role = box.getByRole("combobox", { name: "Role" });
  const days = box.getByRole("combobox", { name: "Link expires in" });
  await role.selectOption("viewer");
  await days.selectOption("1");
  const open = box.getByRole("button", { name: "Reconnect relay…" });
  await expect(box).toContainText("New links only work on this computer");
  await open.click();
  const review = page.getByRole("dialog", { name: "Reconnect the relay?" });
  await expect(review).toContainText("for this run");
  await page.keyboard.press("Escape");
  await expect(open).toBeFocused();
  expect(state.writes).toEqual([]);
  await open.click();
  await review.getByRole("button", { name: "Reconnect relay" }).click();
  await expect(box).toContainText("keep working locally");
  const make = box.getByRole("button", { name: "Make link" });
  await expect(make).toBeDisabled();
  expect(state.writes).toEqual([{ share: true }]);
  await expect(box.getByRole("button", { name: "Let others in…" })).toHaveCount(0);
  state.connect();
  await box.getByRole("button", { name: "Check again" }).click();
  await expect(make).toBeEnabled();
  await expect(role).toHaveValue("viewer");
  await expect(days).toHaveValue("1");
  await make.click();
  await expect(box).toContainText("One person can join as a viewer within 1 day");
  expect(state.writes).toHaveLength(1);
});

test("an offline relay pauses file links without losing the selected version or duration", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Notes.md": "Initial draft" });
  await signIn();
  const state = await relay(page, true);
  await page.goto(drive.url("Notes.md"));
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  await page.getByRole("menuitem", { name: "Share…" }).click();
  const box = dialog(page);
  const copy = box.getByRole("button", { name: "Copy link", exact: true });
  await expect(box).toContainText("keep working locally");
  await expect(copy).toBeDisabled();
  const future = box.getByRole("radio", { name: /Include future edits/ });
  const expiry = box.getByRole("combobox", { name: "Expires in" });
  await future.check();
  await expiry.selectOption("3600");
  state.connect();
  await box.getByRole("button", { name: "Check again" }).click();
  await expect(copy).toBeEnabled();
  await expect(future).toBeChecked();
  await expect(expiry).toHaveValue("3600");
  expect(state.writes).toHaveLength(0);
});
