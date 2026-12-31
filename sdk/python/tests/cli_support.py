"""Run the local CLI against the same disposable drive as an SDK test."""

import os
from pathlib import Path
import subprocess

from support import Case, binary


class CliCase(Case):
    def setUp(self) -> None:
        super().setUp()
        self.local = Path(self.folder())
        self.cli_env = {k: v for k, v in os.environ.items() if not k.upper().startswith("BONITO_")}
        self.cli_env.update(
            HOME=str(self.local), USERPROFILE=str(self.local), BONITO_HOME=str(self.local / ".bonito"),
            BONITO_URL=self.server.url, BONITO_DRIVE=self.name, BONITO_TOKEN=self.server.token,
            NO_PROXY="127.0.0.1,localhost,::1",
        )

    def command(self, *args: str, data: bytes = b"", code: int = 0) -> subprocess.CompletedProcess[bytes]:
        result = subprocess.run(
            [binary(), *args], input=data, env=self.cli_env, capture_output=True, timeout=30,
        )
        if self.server.token.encode() in result.stdout + result.stderr:
            self.fail("The CLI printed the temporary server token")
        self.assertEqual(result.returncode, code, f"bonito {' '.join(args)}: {result.stderr!r}")
        return result

    def cli(self, *args: str, data: bytes = b"") -> str:
        return self.command(*args, data=data).stdout.decode("utf-8")
