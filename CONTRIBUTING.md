# Contributing

## Ground rules for a public repository

This repository is public and its history cannot be unpublished. Nothing in
it may name a real organisation, cluster, account, environment, team, person,
incident or internal ticket — in code, documents, tests, commit messages or
pull request text. Say "a consuming estate", "an environment".

`hack/leak-canary.sh` catches the mechanical half of that and runs as part of
`just check` and again in CI. It cannot read prose, so the rest is a review
rule. Quote a placeholder, never a real value, including in a commit message:
a message is as public as a file and cannot be edited after the push.

## The gate

`just check` is the gate and needs no credentials and no cloud account. It runs:

- `build` compiles every command
- `vet` runs `go vet`
- `lint` runs golangci-lint (after `config verify`)
- `test` runs the unit tests (no Chromium needed)
- `leak-canary`
- `proto-check`: buf lint, breaking changes, and drift of ALL generated code (Go and the
  TypeScript, Python and Kotlin clients: edit the proto, run `just proto`, commit the result)

`just integration` additionally needs Chromium and poppler, both from
`devbox.json`: it starts the real HTTP server and renders the fixtures in
`testdata/`. CI runs it as its own job. `UPDATE_GOLDEN=1 just integration`
rewrites the golden PNGs; review the diff before committing. The tests carry
their own fonts (`testdata/fonts/`, set up in `integration/main_test.go`), so
the goldens do not depend on the host. `just integration-image` runs the same
tests inside the built image (needs docker). `just clients` builds and smoke-tests
the three client libraries (needs network for npm, PyPI and Maven Central), and
`just integration` also runs each of them against a local server.

## Component contract

This repository is held to the
[component contract](https://github.com/truvity/policy/blob/master/docs/contracts/component.md);
its `policy-conformance` check runs in CI.

## Changelog

A pull request that changes what a consumer sees adds its bullet to
`CHANGELOG.md` under `## Unreleased`. A breaking bullet starts with
**Breaking:** and names the adoption step.

## Tooling

Tools come from `devbox.json` through direnv. Add a missing tool with
`devbox add <pkg>@<version>`.

## Commits and pull requests

Small, reviewable pull requests. Pull requests merge by rebase, so a branch
carries no merge commits.
