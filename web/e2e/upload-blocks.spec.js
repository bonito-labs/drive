import { writeFile } from "node:fs/promises";
import { expect, test } from "./helpers.js";

test.use({ seed: "empty" });

const block = 4 << 20;
const tail = 12345;
for (const pattern of ["AAAABAAA", "CDEFGHIJ"]) {
  test(`upload checks and sends each distinct block once for ${pattern} and a short tail`, async ({ page, client, signIn }, info) => {
    const drive = await client.drive();
    await signIn();
    await page.goto(drive.url());
    const bytes = Buffer.alloc(pattern.length * block + tail, pattern[0]);
    for (let i = 0; i < pattern.length; i++) bytes.fill(pattern[i], i * block, (i + 1) * block);
    const path = info.outputPath("sample.bin");
    await writeFile(path, bytes);

    let checks = 0;
    const puts = [];
    page.on("response", (response) => {
      const url = new URL(response.url());
      if (!url.pathname.startsWith(drive.base + "/blocks/")) return;
      const request = response.request();
      if (url.pathname.endsWith("/missing")) checks++;
      if (request.method() === "PUT") puts.push(request.postDataBuffer().length);
    });

    await page.getByRole("button", { name: "New", exact: true }).click();
    const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
    await chooser.setFiles(path);
    await expect(page.getByRole("region", { name: "Uploads" })).toContainText("Done", { timeout: 20_000 });
    expect(Buffer.from(await drive.read("sample.bin")).equals(bytes)).toBe(true);
    const distinct = new Set(pattern).size;
    const sent = puts.reduce((total, size) => total + size, 0);
    expect({ checks, puts: puts.length, sent }).toEqual({ checks: distinct + 1, puts: distinct + 1, sent: distinct * block + tail });
  });
}
