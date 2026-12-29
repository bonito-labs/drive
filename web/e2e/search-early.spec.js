import { expect, test } from "./helpers.js";

test("the search key works as soon as the files are there", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.md": "a" });
  await signIn();
  await page.addInitScript(() => {
    new MutationObserver((_, observer) => {
      if (!document.querySelector(".side .search input")) return;
      observer.disconnect();
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "k", metaKey: true, ctrlKey: true, bubbles: true, cancelable: true }));
    }).observe(document, { subtree: true, childList: true });
  });
  await page.goto(drive.url());
  await expect(page.getByRole("searchbox")).toBeFocused();
});
