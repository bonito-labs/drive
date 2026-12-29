import { expect, test } from "./helpers.js";
import { disconnect, expectStatus } from "./offline.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });
const heading = (page, name) => page.getByRole("heading", { name });
const field = (page) => page.getByLabel("The code its terminal shows");
const ended = "This computer is no longer waiting";
const DEVICE = "**/v1/device/*";
const deviceURL = (client, code) => `${client.url}/v1/device/${encodeURIComponent(code.toUpperCase())}`;

const startDevice = (client, label) => client.send("POST", "/v1/device", { label }, { Authorization: "" });
const answer = (client, device, approve) => client.send("POST", `/v1/device/${device.user_code}`, { approve });
const token = (client, device) => client.send("POST", "/v1/device/token", { device_code: device.device_code }, { Authorization: "" });

async function enter(page, client, code) {
  await page.goto(`${client.url}/device`);
  await field(page).fill(code);
  await button(page, "Continue").click();
}

/** Counts the decisions the page sends, and lets a test lose the answer to the first. */
async function decisions(page, first) {
  const sent = [];
  await page.route(DEVICE, (route) => {
    if (route.request().method() !== "POST") return route.continue();
    sent.push(route.request().postDataJSON().approve);
    return sent.length === 1 && first ? first(route) : route.continue();
  });
  return sent;
}

test("a request that did not open is asked for again without typing the code", async ({ page, client, signIn, problems }) => {
  await signIn();
  const device = await startDevice(client, "bonito on porch");
  const url = deviceURL(client, device.user_code);
  expectStatus(problems, url, 503);
  await page.route(url, (route) => route.fulfill({ status: 503 }));
  await enter(page, client, device.user_code);
  await expect(heading(page, "The request did not open")).toBeVisible({ timeout: 10_000 });
  await expect(heading(page, "No computer to let in")).toHaveCount(0);
  await page.unroute(url);
  await button(page, "Try again").click();
  await expect(page.getByText("bonito on porch")).toBeVisible();
  await button(page, "Refuse").click();
  await expect(heading(page, "Refused")).toBeVisible();
});

test("a mistyped code stays in the field to be corrected", async ({ page, client, signIn, problems }) => {
  await signIn();
  expectStatus(problems, deviceURL(client, "zzzz-zzzz"), 404);
  await enter(page, client, "zzzz-zzzz");
  await expect(heading(page, "No computer to let in")).toBeVisible();
  await expect(button(page, "Try again")).toHaveCount(0);
  await button(page, "Type the code again").click();
  await expect(field(page)).toHaveValue("zzzz-zzzz");
});

test("an approval whose answer was lost is not called refused or missing", async ({ page, client, signIn, problems }) => {
  await signIn();
  const device = await startDevice(client, "bonito on cellar");
  const sent = await decisions(page, async (route) => {
    await route.fetch();
    await disconnect(route, problems);
  });
  await enter(page, client, device.user_code);
  await button(page, "Let it in").click();
  await expect(page.getByRole("alert")).toContainText("The server may already have your answer.");
  expect(sent).toEqual([true]);

  expectStatus(problems, deviceURL(client, device.user_code), 404);
  await button(page, "Refuse").click();
  await expect(heading(page, ended)).toBeVisible();
  await expect(page.getByRole("main")).toContainText("If it is in and should not be, remove it under Agents and devices.");
  await expect(button(page, "Let it in")).toHaveCount(0);
  expect(sent).toEqual([true, false]);
  expect((await token(client, device)).info.label).toBe("bonito on cellar");
});

test("an approval that never arrived goes through on the next click", async ({ page, client, signIn, problems }) => {
  await signIn();
  const device = await startDevice(client, "bonito on garage");
  const sent = await decisions(page, (route) => disconnect(route, problems));
  await enter(page, client, device.user_code);
  await button(page, "Let it in").click();
  await expect(page.getByRole("alert")).toContainText("The server may already have your answer.");
  expect(sent).toEqual([true]);
  await button(page, "Let it in").click();
  await expect(heading(page, "The computer is in")).toBeVisible();
  expect(sent).toEqual([true, true]);
});

test("a request answered elsewhere leads to a new code", async ({ page, client, signIn, problems }) => {
  await signIn();
  const device = await startDevice(client, "bonito on balcony");
  await enter(page, client, device.user_code);
  await expect(page.getByText("bonito on balcony")).toBeVisible();
  await answer(client, device, false);
  expectStatus(problems, deviceURL(client, device.user_code), 404);
  await button(page, "Let it in").click();
  await expect(heading(page, ended)).toBeVisible();
  await expect(page.getByRole("alert")).toHaveText("The request expired or was already answered.");
  await expect(page.getByText("Agents and devices")).toHaveCount(0);
  await button(page, "Type a new code").click();
  await expect(field(page)).toHaveValue("");
});

test("coming back after the request expired says so before a click", async ({ page, client, signIn }) => {
  await signIn();
  const device = await startDevice(client, "bonito on landing");
  const sent = await decisions(page);
  let expires;
  await page.route(DEVICE, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    const response = await route.fetch();
    expires = Date.now() + 3000;
    return route.fulfill({ response, json: { ...await response.json(), expires: new Date(expires).toISOString() } });
  });
  await enter(page, client, device.user_code);
  await expect(button(page, "Let it in")).toBeVisible();
  await expect.poll(() => Date.now() > expires).toBe(true);
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(heading(page, ended)).toBeVisible();
  expect(sent).toEqual([]);
  await answer(client, device, false);
});
