# Check the first handoff

A useful first session ends when a second worker picks up the first worker’s file and the owner can see both changes. A persistent server keeps the working folder available after the laptop closes. A relay is for a drive whose owner prefers to keep the files on their own computer.

## Run locally

From the repository root, use Go 1.26+, Node.js with the built-in test runner and Python 3.10+. On Windows, use `python` where the examples say `python3`.

```sh
python3 scripts/drivecheck.py --rounds 2 --report drive-check.json
```

The command builds the CLI once. Each round uses fresh data for three checks.

1. Run selected Go tests in shuffled order. This step includes console unit tests, first-owner setup, agent permissions, handoff benchmarks, relay outages, restart and registration expiry.
2. Pass an order between independent workers in the [Python example](../sdk/python/examples/order_handoff/README.md).
3. Back up, restore and verify a temporary drive.

The first step uses Bonito’s MCP server and separate test clients for Claude Code and Codex. The first session writes ideas and exits. The second reads the ideas and saves a plan. History must show both authors, and editing the ideas must flag the plan as potentially out of date. This uses temporary credentials without calling a model or changing your agent settings.

The Go tests also check concurrent edits and local settings. When storage limits requests, the drive must still catch up. If one edit is unavailable, the drive must wait for it before applying later edits. A simulated mount process checks that a drive can be mounted again immediately after unmounting.

For [personal drives and agent approval](managed.md), the tests use a local OpenID Connect provider with signed ID tokens. They check that a returning user gets the same private drive, even with registration closed. A real Go MCP client discovers the server, registers, obtains permission and reads the approved folder. Other checks cover concurrent code redemption, folder replacement, expiry and revocation.

The command exits after the requested rounds or the first failing round. It creates no scheduled jobs and requires no model accounts or deployment.

The optional report contains the round number, check name, outcome and elapsed seconds. The default example path is ignored by Git. Run times depend on the machine and the Go build cache.

## Exercise the browser

Install the test dependencies once in `web`. Use the Playwright version pinned in [package.json](../web/package.json).

```sh
cd web
npm install --no-package-lock
npx playwright install chromium webkit
cd ..
python3 scripts/drivecheck.py --rounds 2 --browser
```

To use an installed Chrome browser for the Chromium project, set `BONITO_CHROME_CHANNEL=chrome`. The browser checks start their own loopback servers. They cover owner setup, agent credentials, editing through two independent credentials, sign-out and invitations. They interrupt startup, reload the original sign-in link and check that it still works. They also check storage migration and simulate losing relay access while sharing a file or inviting someone. Every selected test must pass in both browsers. A skipped test or empty spec file fails the round. The browser uses a local TLS fixture. The CLI tests cover the HTTPS proxy path separately.

The [first-run checks](../web/e2e/onboarding.spec.js) start on a fresh drive. They cover skipping and replaying the welcome, keyboard navigation, canceled connections, a narrow screen with browser storage disabled and opening a drive that already has an agent. The [owner setup test](../web/e2e/setup.spec.js) continues through the welcome and passes a real file between two workers.

The browser tests simulate a provider return and check that the requested page reopens. A separate HTTPS test uses the real consent screen, exchanges the code and lists MCP tools without a browser cookie. Only the desktop client's return page is simulated in that flow.

## Improve one outcome per pass

1. **Use the product.** Start with a fresh profile. Try the [persistent drive guide](../packaging/render/README.md) against the setup fixture or a server you already control. Record the first point where you needed a terminal, a guess or an undocumented step. For a local trial, build `web/dev` and run it with `-seed setup`. Treat its printed code as private. The test certificate is for loopback use only.
2. **Get independent feedback.** Give one reviewer the README and ask where the data lives, who pays for hosting and what happens if the laptop sleeps. Give another the sign-in and handoff flow and ask them to recover from a lost response or an offline relay. A third reviewer can check whether the tests prove each claim. Share only code and redacted results. Keep setup codes, tokens, raw links and user files private.
3. **Reproduce one issue.** Save a failing test for the observed behavior. Include a normal case, an interruption and a retry. A new reader should be able to predict the result from the UI or the guide.
4. **Fix and rerun.** Run the smallest relevant test, then two fresh rounds of the command above. Record the change, the result and any remaining uncertainty. A timing improvement only counts when the same work still completes.
5. **Check the boundary.** Local tests verify the software and workflow. Public availability, hosting costs and performance across regions need separate evidence from a real deployment. Keep those claims out of release notes until measured.

The broader [release checks](../scripts/gate.sh) include mount behavior and separate opt-in tasks that call real agent accounts. Gate 13 checks the local walkthrough with sample writes. Gate 14 measures actual agent tasks when explicitly enabled.

## Benchmark agent handoffs

From a checkout with Go 1.26 or newer, start a temporary server and measure concurrent writes and verified reads.

```sh
go run ./bench/agents -agents 16 -rounds 10 -bytes 1024
```

The [remote benchmark](../bench/agents/README.md) can also run against an existing server from multiple machines. Each client writes its own file, then reads a peer's file and checks the revision and contents. The [benchmark guide](../bench/agents/README.md) explains the JSON output and workload limits. The [Agent benchmarks workflow](../.github/workflows/agent-benchmarks.yml) runs 2 through 1,000 clients on one runner and saves the raw reports. These measurements cover local HTTP traffic. They do not establish capacity across remote machines.

## More checks

Run these from the repository root.

```sh
sh scripts/check.sh     # formatting, vet, builds for every platform and the short tests
scripts/gate.sh         # the claims Bonito has to prove, one by one
go run ./bench -target serve -quick   # speed on your machine
```

`test/chaos` kills servers and mounts, cuts the network and then looks for every line that was saved.
