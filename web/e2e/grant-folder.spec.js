import { dialog, expect, test } from "./helpers.js";

test.use({ seed: "empty", screenshot: "off", trace: "off" });

const button = (page, name) => dialog(page).last().getByRole("button", { name, exact: true });
const scope = (page) => dialog(page).getByRole("combobox", { name: "Access to" });
const permission = (page) => dialog(page).getByRole("combobox", { name: "Permission" });

async function expectFolder(page, folder) {
  await expect(scope(page)).toHaveValue("folder");
  await expect(dialog(page).locator(".agent-folder")).toContainText(`Only ${folder}`);
}

async function open(page, client, signIn) {
  const drive = await client.drive({ "Invoices/": "" });
  await signIn();
  await page.goto(drive.url("", "access"));
  await page.getByRole("button", { name: "Connect an agent" }).click();
  await permission(page).selectOption("read");
  return drive;
}

async function choose(page, action, folder) {
  if (await scope(page).inputValue() === "drive") await scope(page).selectOption("folder");
  else await button(page, action).click();
  await button(page, folder).press("Enter");
  await button(page, "Use this folder").click();
  await expectFolder(page, folder);
}

async function submit(page) {
  const sent = page.waitForResponse((r) => r.url().endsWith("/v1/tokens") && r.request().method() === "POST");
  await button(page, "Continue").click();
  const response = await sent;
  if (response.ok()) await button(page, "Done").click();
  return { status: response.status(), grants: response.request().postDataJSON().grants };
}

async function grantsFor(client, drive) {
  const { tokens } = await client.send("GET", "/v1/tokens");
  return tokens.flatMap((token) => token.grants ?? []).filter((grant) => grant.drive === drive.id);
}

for (const replace of [false, true]) {
  test(`connecting an agent asks again if the folder is ${replace ? "replaced" : "renamed"} during submission`, async ({ page, client, signIn, problems }) => {
    await page.setViewportSize({ width: 640, height: 568 });
    const drive = await open(page, client, signIn);
    await choose(page, "Choose folder", "Invoices");
    const { id, rev } = await drive.stat("Invoices");
    problems.allow(replace ? /status of 409 .*\/v1\/tokens$/ : /status of 404 .*\/v1\/tokens$/);
    await page.route("**/v1/tokens", async (route) => {
      const ops = [{ kind: "move", id, base: rev, to: "Paid" }];
      if (replace) ops.push({ kind: "mkdir", path: "Invoices" });
      await drive.commit(ops);
      await route.continue();
    }, { times: 1 });

    const grant = { drive: drive.id, folder: "Invoices", write: false };
    expect(await submit(page)).toEqual({ status: replace ? 409 : 404, grants: [{ ...grant, folder_id: id }] });
    expect(await grantsFor(client, drive)).toEqual([]);
    await expect(dialog(page).getByRole("alert")).toContainText("Choose");
    await expectFolder(page, "Invoices");
    await expect(permission(page)).toHaveValue("read");
    await expect(button(page, "Continue")).toBeDisabled();
    expect(await dialog(page).evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
    await button(page, "Change folder").click();
    await button(page, "Cancel").click();
    await expect(button(page, "Continue")).toBeDisabled();
    await expectFolder(page, "Invoices");

    const folder = replace ? "Invoices" : "Paid";
    await choose(page, "Change folder", folder);
    await expect(dialog(page).getByRole("alert")).toHaveCount(0);
    const current = await drive.stat(folder);
    expect(await submit(page)).toEqual({ status: 200, grants: [{ ...grant, folder, folder_id: current.id }] });
    expect(await grantsFor(client, drive)).toEqual([{ ...grant, folder }]);
  });
}

test("canceling a folder choice cannot submit the whole drive, and explicitly choosing the drive drops the folder ID", async ({ page, client, signIn }) => {
  const drive = await open(page, client, signIn);
  await scope(page).selectOption("folder");
  await button(page, "Cancel").click();
  await expect(scope(page)).toHaveValue("folder");
  await expect(button(page, "Continue")).toBeDisabled();
  await choose(page, "Choose folder", "Invoices");
  await scope(page).selectOption("drive");
  expect(await submit(page)).toEqual({ status: 200, grants: [{ drive: drive.id, folder: "", write: false }] });
  expect(await grantsFor(client, drive)).toEqual([{ drive: drive.id, write: false }]);
});

test("choosing the drive root in the picker shows the whole drive before continuing", async ({ page, client, signIn }) => {
  const drive = await open(page, client, signIn);
  await choose(page, "Choose folder", "Invoices");
  await button(page, "Change folder").click();
  await button(page, drive.name).click();
  await button(page, "Use this folder").click();
  await expect(scope(page)).toHaveValue("drive");
  await expect(dialog(page).locator(".agent-drive")).toHaveText(drive.name);
  expect(await grantsFor(client, drive)).toEqual([]);
  expect(await submit(page)).toEqual({ status: 200, grants: [{ drive: drive.id, folder: "", write: false }] });
});
