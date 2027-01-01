import { execFileSync } from "node:child_process";
import { tmpdir } from "node:os";
import { join } from "node:path";

export default function build() {
  const extension = process.platform === "win32" ? ".exe" : "";
  process.env.BONITO_DEV = join(tmpdir(), `bonito-e2e-dev-${process.pid}${extension}`);
  execFileSync("go", ["build", "-o", process.env.BONITO_DEV, "./dev"], { cwd: new URL("..", import.meta.url), stdio: "inherit" });
  return async () => (await import("node:fs/promises")).rm(process.env.BONITO_DEV, { force: true });
}
