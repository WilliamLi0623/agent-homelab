**English** · [简体中文](CONTRIBUTING.zh-CN.md) · [繁體中文](CONTRIBUTING.zh-TW.md) · [日本語](CONTRIBUTING.ja.md) · [한국어](CONTRIBUTING.ko.md)

# Contributing

Agent Homelab is an experimental, single-maintainer project. Issues and pull requests
are welcome, but there is no support commitment and review happens as time allows.
Read the [public overview](README.md) and the [security policy](SECURITY.md) first.
Hermes Kanban owns scheduling in the selected design; preserved legacy Controller
code, service units and bootstrap scripts are archival, not a path for a new
installation.

You can build and test the source without a homelab, provider login, personal CLI
profile or deployment wrapper. The [source bootstrap guide](docs/development/bootstrap.md)
lists the prerequisites. A source pass does not prove live enforcement, authenticated
tool use, account isolation or installation readiness.

#**English** · [简体中文](CONTRIBUTING.zh-CN.md) · [繁體中文](CONTRIBUTING.zh-TW.md) · [日本語](CONTRIBUTING.ja.md) · [한국어](CONTRIBUTING.ko.md)

# Contributing from a fork

1. Fork the repository and create a topic branch from `main`.
2. For behavior changes, add a failing regression test first, then the fix. Run
   `gofmt` only on the Go files you change.
3. Run the merge gate from the repository root:

   ```sh
   go build ./...
   go vet ./...
   go test ./... -count=1
   git diff --check
   bash scripts/check-public-hygiene.sh
   python3 -m venv .venv && .venv/bin/pip install --require-hashes -r tests/requirements.txt
   go run ./cmd/contract-runner -python .venv/bin/python
   ```

   The contract tests need the packages pinned in `tests/requirements.txt`; CI
   installs them the same way (see [docs/ci.md](docs/ci.md)).

   UI changes also run `npm --prefix ui ci --no-audit --no-fund`,
   `npm --prefix ui test -- --run` and `npm --prefix ui run build`. Changes under
   `scripts/` also run `bash scripts/test-check-scripts.sh`. Linux-only behavior
   needs a Linux run.

   Local quirks: the `internal/sessionruntime` tests need OpenSSH `ssh-keygen` on
   `PATH`. Some tests create Unix sockets under the temporary directory, whose path
   is limited to about 100 bytes, so use a short `TMPDIR` without spaces (for
   example `TMPDIR=/tmp/ah`, mode 0755) and run with `umask 022`. A failure that
   names `AF_UNIX path too long` or a missing `ssh-keygen` is an environment
   problem, not a product failure.
4. Open a pull request against `main`. Describe the change, the commands you ran
   and their results, including skips and failures. Keep one topic per pull request.

CI runs on GitHub-hosted runners. For pull requests from forks, a maintainer must
approve each workflow run before it starts; a maintainer reads the diff first and
does not approve runs that change `.github/`, `scripts/`, tests or build inputs
without a review. Until approval the CI check shows as pending, which is expected.

Documentation-only changes need no new tests, but check accuracy, relative links,
placeholders and that every command you mention exists.

## Commit requirements

CI checks the author and committer address of every commit in a pull request
(`scripts/check-commit-identity.sh`). Your commits must therefore use your GitHub
noreply address, which GitHub shows under Settings > Emails when "Keep my email
addresses private" is on. It has the form of the example below, with your own
numeric ID and login:

```sh
git config user.email "12345678+your-login@users.noreply.github.com"
```

The same check rejects any other e-mail address written in a commit message, so do
not add `Signed-off-by` or `Co-authored-by` trailers with a personal address. To fix
existing commits on your own branch, amend or rebase them with the noreply address
and force-push the branch of your fork.

Signed commits are welcome but not required from outside contributors, and no
Developer Certificate of Origin sign-off is required. By opening a pull request you
agree that your contribution is dual-licensed under both the [Apache License, Version 2.0](LICENSE) and the [MIT License](LICENSE-MIT), without any additional terms or conditions.

## Credentials and private data

Local synthetic tests need no production or model credentials. Use documentation
values such as `example.invalid`, `192.0.2.0/24`, `<user>`, `<home>` and
`<repo-root>`. Keep real topology, credential locations, account e-mails, tokens and
device codes out of source, logs, commit messages and pull request text. Report
suspected leaks privately by location and category, as described in
[SECURITY.md](SECURITY.md).

## Maintainer and agent workflow

The maintainer develops this project with several AI coding agents.
[AGENTS.md](AGENTS.md) is their working instruction file and the
[project board](docs/CURRENT_STATE.md) records the maintainer's status, decisions and
open gates. Outside contributors do not need either to submit a pull request; they
explain why some documents read like internal records.

Inside that workflow the roles are:

| Role | Responsibility |
| --- | --- |
| Implementer | Works on one assigned scope in its own worktree, one writer per surface; implements, validates and returns an exact candidate commit. |
| Orchestrator | Assigns disjoint surfaces, resolves dependencies, verifies handoffs and maintains the board. |
| Independent reviewer | Reviews an immutable SHA or range authored by someone else and records findings without editing the candidate. |
| Verifier / runtime operator | Ties test or installation evidence to the reviewed source and artifact hashes within an explicitly authorized environment. |
| Owner | Decides architecture, credentials and permissions; keeps the final merge, publication and live-operation gates. |

Candidates are frozen before review: a review names the full base and commit SHAs,
scope, changed files, commands, exit codes, environment and known gaps. A changed
candidate needs a new review. Reviewers do not edit the primary tree, and tests that
write files run in a separate scratch copy. P0/P1 findings, violated invariants and
failed mandatory gates block integration; unavailable evidence stays pending. The
handoff, review and verification formats are in [AGENTS.md](AGENTS.md). Maintainer
commits additionally use the deployment's configured signer and noreply identity, as
described in [commit signing](docs/development/git-signing.md).

Passing source checks or receiving review approval grants no publication or
deployment authority; the [release checklist](docs/release-checklist.md) records the
separate evidence and owner gates.
