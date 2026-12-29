# MCP tool trials

Run from the repository root with Go.

```sh
go test ./internal/mcp/evals -run '^TestToolTrials$' -count=1 -v
go test ./internal/mcp/evals -run '^TestToolTrials$/^restore$' -count=1 -v
```

Each JSON file gives a user request, a fixed script and a success criterion for one tool on a normal writable drive. The tests discover the tools over loopback HTTP, then give each task its own temporary store. They need no model, account, mount or external service. An agent and a teammate have separate MCP sessions on the same drive. Their calls run in the order specified.

The log counts every attempted `tools/call`, including expected refusals. It reports calls by task and by invoked tool. Initialization, discovery, seeding and grading are separate. The schema count uses one JSON encoding per tool including the trailing newline, matching `TestToolsAreSmall`. Server instructions are measured separately. IDs, clocks and elapsed times vary between runs.

## Reading a case

- Each `seed` item writes or deletes a path as the owner, in its own commit.
- A call uses the primary session unless `actor` is `other`. An `error` of true requires a tool refusal. A transport failure always fails the trial.
- An argument such as `$2.file_id` or `$2.rev` comes from the second response. An undo uses `$6.review` and `$6.seqs` from the same preview. A reference like `$1.trash:menu.txt` requires one matching row in that listing. The script never gets values from the grader.
- `contains` and `excludes` check response text. `rows` specifies the complete listing, count rows or search blocks in any order, or ordered history lines without timestamps. `bytes` checks the entire framed text payload for a byte read.
- In the history trial, `$owner` in an expected row is the user ID recorded on the seeded file. The grader gets it from the drive independently of the tool reply.
- `commit` specifies all operations in one commit in order. Omit it to require no commit. Its optional `content` checks intermediate bytes.
- `files` gives the complete final set of live files, including unchanged files and all line endings. The owner checks saved versions and identities, including nested moves, trash and untouched files. The `oracle` describes what the case distinguishes.

To revise a script, keep the task, seed and required outcomes fixed. A different tool response format may require changes to the response parser and grader in the Go tests. These small fixtures exercise specific workflows. Model performance and concurrent scheduling are outside their scope.
