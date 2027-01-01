import { execFileSync } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

export default async function build() {
  // Every worker uses this run's directory for its server and seeded data.
  const dir = await mkdtemp(join(tmpdir(), "bonito-e2e-"));
  const cleanup = () => rm(dir, { recursive: true, force: true, maxRetries: 5 });
  process.env.BONITO_DEV = join(dir, process.platform === "win32" ? "dev.exe" : "dev");
  try {
    execFileSync("go", ["build", "-o", process.env.BONITO_DEV, "./dev"], { cwd: new URL("..", import.meta.url), stdio: "inherit" });
    return cleanup;
  } catch (error) {
    await cleanup();
    throw error;
  }
}
