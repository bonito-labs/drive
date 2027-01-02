"""Run the Bonito Drive onboarding and handoff checks locally, then exit."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]

# A renamed, skipped or missing test must not leave an apparently green run.
CASES = {
    "internal/server": [
        "TestBrowserSetupOnce", "TestBrowserSetupLostResponse",
        "TestBrowserSetupRequiresOptInOnCreation", "TestBrowserSetupRecovery",
        "TestBrowserSetupRetryAfterConflict", "TestBrowserSetupEndsOnOtherDevice",
        "TestManagedLogin", "TestManagedLoginBinding", "TestManagedLoginKeepsNewerSession",
        "TestManagedLoginClaims", "TestManagedLoginAvailability", "TestManagedLoginConfiguration",
        "TestManagedLoginDiscoveryRecovers", "TestAgentOAuthMCP", "TestAgentOAuthGrant",
        "TestAgentOAuthDeclineAndLogout", "TestAgentOAuthConcurrentRedemption", "TestAgentOAuthExpiry",
        "TestAgentOAuthApprovalFollowsFolderIdentity", "TestAgentOAuthChoices", "TestAgentOAuthCallbacks",
        "TestRelayRestartPreservesCredentials", "TestRelayShareOffStopsDespiteRestartError",
    ],
    "internal/cli": [
        "TestBrowserSetupBehindProxy", "TestBrowserSetupCodeStaysOutOfChildren",
        "TestManagedSignInOptions",
        "TestCloudProvision", "TestCloudProvisionRejectsLAN",
        "TestConnectLimitsTheAgent", "TestConnectSandbox", "TestQuickstartAgentHandoff",
        "TestMountAppendLog", "TestMountInstance",
        "TestRelayOfflineStartup", "TestRelayJoin", "TestRelayRemembered",
        "TestRelayRememberInterruptedSwitch", "TestHostedRelayRestartReplacement",
        "TestRelayFileAndFollowerLinks", "TestHostedRelayLifecycle", "TestHostedServiceJoin",
    ],
    "internal/store": [
        "TestBrowserSetupStaysLocal", "TestBucketReportsPendingScan", "TestLinkABucketWhileServing",
        "TestSharedLocalSettingsWhileSaving", "TestSharedBlocksSideBySide",
        "TestSharedCatchesUpAlongsideOtherReaders", "TestSharedCatchUpStopsAtUnavailableRound",
        "TestSharedCatchesUpDuringSnapshotCheck", "TestManagedPrivateDrives",
        "TestManagedConcurrentSignIn", "TestManagedRegistration", "TestManagedRevokeAndRemove", "TestManagedRestore",
    ],
    "internal/relay": ["TestServe", "TestPairReleasesClientOnConcurrentDisconnect"],
    "internal/relayhost": ["TestRelayHandoff", "TestRetryInitialUntilCanceled"],
    "internal/relaypool": ["TestResilientRecovery", "TestResilientConcurrent"],
    "internal/relayregistry": [
        "TestExpiryProtectsExistingDrives", "TestExpiryWaitsForAWorkingListener",
        "TestExpiryCancelsConcurrentRegistration", "TestExpiryRacesFirstRegistration",
    ],
    "bench/agents": ["TestHandoffs", "TestRemoteHandoffs"],
    "web": ["TestJS"],
}


def go_checks(env: dict[str, str]) -> None:
    required = {(package, name) for package, names in CASES.items() for name in names}
    pattern = "^(" + "|".join(sorted({name for _, name in required})) + ")$"
    result = subprocess.run(
        ["go", "test", "-json", "-count=1", "-shuffle=on", "-timeout=4m",
         "-run", pattern, *("./" + pkg for pkg in CASES)],
        cwd=ROOT, env=env, stdout=subprocess.PIPE, text=True, encoding="utf-8",
    )
    events = [json.loads(line) for line in result.stdout.splitlines()]
    for event in events:
        if event["Action"] == "pass" and "Test" in event:
            package = event["Package"].removeprefix("github.com/bonito-labs/drive/")
            required.discard((package, event["Test"]))
    if result.returncode or required:
        failed = {e.get("Package") for e in events if e["Action"] == "fail"}
        for event in events:
            package = event.get("Package")
            if "Output" not in event or (package and failed and package not in failed):
                continue
            name = event.get("Test", "").split("/")[0]
            if name and (package.removeprefix("github.com/bonito-labs/drive/"), name) not in required:
                continue
            print(event["Output"], end="", file=sys.stderr)
        missing = ", ".join(f"{p}/{name}" for p, name in sorted(required))
        raise RuntimeError("Required checks did not pass: " + (missing or "Go test process"))


def verify_browser_checks(report: dict, specs: list[str], projects: list[str]) -> None:
    # Playwright can exit successfully with skipped tests or an empty spec file.
    missing = set(specs)
    suites = list(report["suites"])
    while suites:
        suite = suites.pop()
        suites.extend(suite.get("suites", []))
        for spec in suite["specs"]:
            file = Path(spec["file"]).name
            passed = {
                test["projectName"] for test in spec["tests"]
                if test["status"] == "expected" and test["results"]
                and all(result["status"] == "passed" for result in test["results"])
            }
            absent = set(projects) - passed
            if absent:
                raise RuntimeError(f"{file} / {spec['title']} did not pass in {', '.join(sorted(absent))}")
            missing.discard(file)
    if missing:
        raise RuntimeError("No browser tests ran for " + ", ".join(sorted(missing)))


def browser_checks(env: dict[str, str]) -> None:
    web = ROOT / "web"
    projects = ["chromium", "webkit"]
    specs = ["setup.spec.js", "onboarding.spec.js", "narrow-onboarding.spec.js", "no-drives.spec.js",
             "signin-recovery.spec.js", "access.spec.js",
             "signin-managed.spec.js", "agent-access.spec.js", "oauth.spec.js",
             "people-actions.spec.js", "invite-form.spec.js",
             "relay-availability.spec.js", "storage.spec.js"]
    for spec in specs:
        if not (web / "e2e" / spec).is_file():
            raise RuntimeError(f"Missing browser check: web/e2e/{spec}")
    cli = subprocess.check_output(
        ["node", "-p", "require.resolve('@playwright/test/cli')"],
        cwd=web, env=env, text=True,
    ).strip()
    with tempfile.TemporaryDirectory(prefix="bonito-browser-") as tmp:
        report = Path(tmp) / "tests.json"
        subprocess.run(
            ["node", cli, "test", "--forbid-only", "--reporter=list,json",
             "--output", str(Path(tmp) / "artifacts"), *(f"--project={p}" for p in projects), *specs],
            cwd=web, env={**env, "PLAYWRIGHT_JSON_OUTPUT_FILE": str(report)}, check=True,
        )
        verify_browser_checks(json.loads(report.read_text(encoding="utf-8")), specs, projects)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--rounds", type=int, default=1, help="number of independent passes")
    parser.add_argument("--browser", action="store_true", help="also exercise Chromium and WebKit")
    parser.add_argument("--report", type=Path, help="write step names, outcomes and timings as JSON")
    args = parser.parse_args()
    if args.rounds < 1:
        parser.error("--rounds must be positive")
    for tool in ("go", "node"):
        if not shutil.which(tool):
            parser.error(f"{tool} is required on PATH")

    results = []
    with tempfile.TemporaryDirectory(prefix="bonito-check-") as folder:
        env = {k: v for k, v in os.environ.items() if not k.upper().startswith("BONITO_")}
        if "BONITO_CHROME_CHANNEL" in os.environ:
            env["BONITO_CHROME_CHANNEL"] = os.environ["BONITO_CHROME_CHANNEL"]
        env["PYTHONDONTWRITEBYTECODE"] = "1"
        env["BONITO_BIN"] = str(Path(folder) / ("bonito.exe" if os.name == "nt" else "bonito"))
        subprocess.run(["go", "build", "-o", env["BONITO_BIN"], "./cmd/bonito"],
                       cwd=ROOT, env=env, check=True)

        def python(script: str) -> None:
            subprocess.run([sys.executable, script], cwd=ROOT, env=env, check=True)

        checks = [
            ("Go and console tests for setup, relay recovery and handoffs", lambda: go_checks(env)),
            ("Two independent workers", lambda: python("sdk/python/examples/order_handoff/smoke.py")),
            ("Backup, restore and verify", lambda: python("packaging/backup/test_backup.py")),
        ]
        if args.browser:
            checks.append(("Chromium and WebKit", lambda: browser_checks(env)))
        for number in range(1, args.rounds + 1):
            for name, run in checks:
                print(f"[{number}/{args.rounds}] {name}", flush=True)
                started = time.monotonic()
                passed = False
                try:
                    run()
                    passed = True
                except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
                    print(f"{name} failed: {error}", file=sys.stderr)
                results.append(dict(round=number, check=name, passed=passed,
                                    seconds=round(time.monotonic() - started, 2)))
            if args.report:
                args.report.write_text(json.dumps(results, indent=2) + "\n", encoding="utf-8")
            if not all(result["passed"] for result in results):
                print("Fix the failing step before repeating this run.", file=sys.stderr)
                return 1
    print(f"Passed {len(results)} checks across {args.rounds} round(s).")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
