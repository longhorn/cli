# Longhorn CLI: guide for contributors and coding agents

This file is the single source of truth for humans and coding agents (GitHub
Copilot, Claude, Cursor, etc.) working on `longhorn/cli`. When it disagrees with a
tool-specific file, this file wins. `.github/copilot-instructions.md` only points
here.

Read [Rules for changes](#rules-for-changes), [Build, test and validate](#build-test-and-validate)
and [Commits and pull requests](#commits-and-pull-requests) before changing
anything, and [Code review](#code-review) before reviewing a pull request. The
rest is a map of the codebase.

## Project overview

This repository builds `longhornctl`, the command-line tool for Longhorn manual
operations: installing and checking preflight requirements, trimming volumes,
exporting and getting replicas, calculating checksums, and diagnosing the health of
a Longhorn system. User documentation is in the [Longhorn docs](https://longhorn.io/docs/)
and the generated reference under [`docs/`](docs/longhornctl.md).

It produces **two binaries** from one module:

- `longhornctl` (`cmd/remote/`): runs on the user's machine, outside the cluster.
  It talks to the Kubernetes API and the Longhorn API using a kubeconfig. For work
  that must happen on a node, it creates a DaemonSet (plus ConfigMap and RBAC when
  needed) that runs the `longhornctl-local` binary from the `longhornio/longhorn-cli`
  image, waits for it, collects the output from the pod logs, and cleans up.
- `longhornctl-local` (`cmd/local/`): runs inside those DaemonSet pods, with the
  node's root file system mounted at `/host`. It does the node-level work: package
  manager calls, kernel modules, services, mounts, NVMe/SPDK, replica files.

The same code is also released as the `longhornio/longhorn-cli` container image.
The default image of the remote binary is `longhornio/longhorn-cli:<its own version>`
(`pkg/consts/longhornctl.go`), so the two binaries are expected to be the same
version.

The main issue tracker is `longhorn/longhorn`, not this repository. Design context
for a change usually lives in the linked issue.

## Repository structure

| Directory | Purpose |
| --- | --- |
| `cmd/remote/` | `longhornctl` entrypoint (`longhornctl.go`) and Cobra subcommands in `cmd/remote/subcmd/`: `install`, `check`, `trim`, `export`, `get`, `checksum`, `diagnose`, `version`, `global-options`, `doc` |
| `cmd/local/` | `longhornctl-local` entrypoint (`longhornctl-local.go`) and subcommands in `cmd/local/subcmd/`: `install`, `check`, `trim`, `export`, `get`, `recover`, `version` |
| `pkg/remote/` | Logic of the remote commands: `preflight/` (checker, installer), `replica/` (getter, exporter), `volume/` (trimmer, checksum requester), `diagnose/` (health checks). They build the DaemonSets and read the results |
| `pkg/local/` | Logic run inside the pods: `preflight/` (checker, installer, and `packagemanager/` for apt, yum, zypper, transactional-update, pacman, binary), `replica/` (getter, exporter, recoverer and `recoverer/` helpers, SPDK helpers), `volume/` (trimmer) |
| `pkg/consts/` | Command, subcommand and flag names, environment variable names, app/container names, images, timeouts |
| `pkg/types/` | Shared types: `GlobalCmdOptions`, `NodeCollection`/`LogCollection` (results returned from pods), pod, replica, volume and log types |
| `pkg/utils/` | Helpers: logging setup and `CheckErr` (`cmd.go`), OS/package manager detection (`os.go`), YAML and image-name helpers (`common.go`) |
| `pkg/utils/kubernetes/` | Kubernetes client, DaemonSet preparation and monitoring, pod log collection, RBAC creation |
| `pkg/utils/longhorn/` | Longhorn API client wrapper and data directory lookup |
| `meta/` | `Version`, `GitCommit`, `BuildDate` filled in by `-ldflags` |
| `deploy/` | Standalone example manifests (`install.yaml`, `check.yaml`) of the preflight DaemonSets. The Go code does not read them |
| `docs/` | Generated command reference (one Markdown file per command) |
| `scripts/` | `build`, `validate`, `test`, `ci`, `package`, `doc`, `version`, `release`, used by the Dockerfile and the Makefile |
| `package/` | Release image `Dockerfile` |
| `.github/` | CI workflows, PR template, Mergify config, `scripts/check_go_imports.py` |
| `vendor/` | Vendored dependencies (checked in) |

## Architecture notes

### Remote and local mirror each other

Most features exist in two halves with the same name: `cmd/remote/subcmd/<verb>.go`
and `pkg/remote/<noun>/` on one side, `cmd/local/subcmd/<verb>.go` and
`pkg/local/<noun>/` on the other. The remote half runs the local half in a pod.
When you add or change a feature, change both halves and keep their flags,
environment variables and result formats consistent.

- Command names come from `pkg/consts/cmd.go`: a verb (`install`, `check`, `trim`,
  `export`, `get`, `recover`, ...), then a noun (`preflight`, `replica`, `volume`),
  then an optional action (`stop`). Add new names there and reuse them.
- Global flags are registered once in `cmd/remote/longhornctl.go` and
  `cmd/local/longhornctl-local.go` and passed down as `types.GlobalCmdOptions`.
  `utils.SetGlobalOptionsRemote/Local` redeclare them on each subcommand so they
  can also be given after the subcommand name.
- Remote flags reach the pod as environment variables (`pkg/consts/environment.go`)
  set on the DaemonSet. The local command reads the same variable as the default of
  its flag, for example with `utils.ConvertStringToTypeOrDefault(os.Getenv(...))`.
  A new option therefore needs: the remote flag, the env var constant, the
  DaemonSet env entry, and the local flag.
- Results travel back as log output of an `output` container. The local side prints a
  `types.NodeCollection` (JSON, or to `--output-file`), and the remote side parses
  each pod's log, groups it by node and prints YAML. Do not print anything else to
  stdout of the output container, or parsing will fail. Use the logger (stderr) for
  messages.

### Command lifecycle

Each operation is a struct with `Init`, `Run` and `Cleanup` (and often `Validate`),
called from Cobra's `PreRun`, `Run` and `PostRun`. Rules:

- Only the `cmd/` layer calls `utils.CheckErr` (logs the error and exits 1). Code in
  `pkg/` returns errors.
- Cleanup deletes everything the run created (DaemonSet, ConfigMap, RBAC objects,
  exposed devices, mounts) and must be safe to run when the creation was only
  partial. The remote commands typically call it in `PreRun` to remove leftovers of
  an earlier interrupted run, and again in `PostRun`. Exceptions are deliberate, for
  example Container Optimized OS keeps its DaemonSet running.
- DaemonSets are named after `consts.AppName*` and labelled `app=<name>`. Pod
  monitoring and log collection select by that label.
- Waiting for pods goes through `kubeutils.MonitorDaemonSetContainer` with a
  condition (`WaitForDaemonSetContainersReady` or `...Exit`) and a tolerance from
  `consts.ContainerConditionMaxToleration{Short,Medium,Long}`. Pick the tolerance by
  how long the task can legitimately run.
- `kubeutils.PrepareDaemonSet` applies the common fields (node selector,
  tolerations, image pull secret). Use it for every new DaemonSet, and wrap images
  with `utils.BuildImageName` so `--image-registry` works.

### Platform support

`scripts/build` builds both binaries for `linux` and `darwin`, `amd64` and `arm64`.
Code that only works on Linux (SPDK, NVMe, mounts, loop devices) lives in
`*_linux.go` files with a `//go:build linux` tag and has a `*_other.go` counterpart
with `//go:build !linux` so the package still compiles on macOS. Keep the counterpart
in step with the Linux API. The remote binary must stay buildable on macOS.

### Preflight and package managers

`pkg/local/preflight/packagemanager.PackageManager` is the interface over the
distribution tools (`apt`, `yum`, `zypper`, `transactional-update`, `pacman`,
`binary`). `utils.GetPackageManagerType` picks one from `/etc/os-release`. Add support
for a new OS by implementing the interface and wiring it in `packagemanager.New` and
the detection. `packagemanager/mocks/PackageManager.go` is generated by mockery.
Regenerate it when the interface changes instead of editing it.

### Diagnose

`pkg/remote/diagnose/diagnoser.go` has an ordered list of checks. To add one,
implement a `checkFunc` and add it to `checks()`, after the components it depends
on. Update `TestDiagnoserChecks`, which pins the list.

### Documentation

`docs/` is generated by `longhornctl doc` through `scripts/doc`, which runs the
built `bin/longhornctl-linux-<arch>`. It is checked in and is not verified by CI, so
regenerate it in the same commit whenever you change a command's name, flags,
description or examples. Descriptions (`Short`, `Long`, `Example`, flag usage) are
user-facing text, so write them carefully.

### Compatibility surface

Users script these. Treat them as public API:

- Command, subcommand and flag names and defaults, and the environment variables
  that carry them to the pods.
- The YAML and JSON result formats, and the exit code.
- Resource names created in clusters (`consts.AppName*`, containers, RBAC) and the
  node paths the tools use.
- The `deploy/*.yaml` examples, which users may copy.

Pods can run an older or newer image than the CLI (`--image`), so avoid changing the
contract between `longhornctl` and `longhornctl-local` without a reason.

## Rules for changes

- Keep changes small and focused on the linked issue. Do not mix unrelated
  refactors with a fix.
- **Do not change behavior unintentionally.** For refactors and fixes, preserve
  existing logic, return values, error semantics, output and flags unless the issue
  says otherwise. When in doubt, add a test that pins the old behavior.
- Errors must not be dropped. Wrap them with actionable context using
  `github.com/pkg/errors` (`errors.Wrap`, `errors.Wrapf`), which most of the code
  uses. `fmt.Errorf` with `%w` also appears. Follow the surrounding file and do not
  mix both in one function.
- Logging uses `logrus`. Do not log secrets, and do not add noisy logs in polling
  loops.
- Be careful with concurrency: avoid goroutine leaks, always propagate `context`,
  and give every wait a timeout.
- These commands touch real nodes and clusters, so fail safe. Validate input in
  `Validate()` before creating resources, make operations idempotent and re-runnable,
  and never leave exposed devices, mounts or DaemonSets behind on a failure path.
- Do not widen privileges casually. The DaemonSets run privileged with the host
  mounted. A change to `securityContext`, `hostPath`, `hostPID`/`hostNetwork` or RBAC
  rules must be justified in the PR, and RBAC rules should be the minimum the command
  needs.
- Do not edit files under `vendor/` by hand. Change `go.mod`, then update the vendor
  directory with `go mod tidy && go mod vendor`. Dependency bumps are normally made
  by Renovate and are not part of feature/fix PRs.
- Do not add new dependencies without a clear need.
- Do not edit `docs/*.md` or `packagemanager/mocks/*` by hand. Regenerate them.
- Use `any` instead of `interface{}` in new code.

## Code style

- Format with `gofmt`/`go fmt`; `go vet` and `golangci-lint` must pass.
  `golangci-lint` runs with its default configuration (there is no `.golangci.yml`)
  at the version pinned in the `Dockerfile`.
- Import groups are enforced by `.github/scripts/check_go_imports.py`. Within the
  `import (...)` block, separate groups with a blank line in this order:
  1. standard library
  2. third-party, non-Kubernetes
  3. Kubernetes (`k8s.io/...`, `sigs.k8s.io/...`) without alias
  4. Kubernetes with alias (e.g. `corev1 "k8s.io/api/core/v1"`)
  5. other Longhorn modules (`github.com/longhorn/...` except this repo)
  6. this repo (`github.com/longhorn/cli/...`)

  In each group, no-alias imports come before aliased imports. Run the script
  locally on changed files when unsure:
  `git diff --name-only origin/master...HEAD -- '*.go' | python3 .github/scripts/check_go_imports.py`
- Comment only what needs clarification: non-obvious reasons, invariants, and
  workarounds. Do not narrate the code. Exported types and functions keep a doc
  comment, as the existing code does.
- Spell-check is enforced by `codespell` on pull requests (it skips `vendor/`,
  `scripts/`, YAML files, `go.mod` and `go.sum`).

## Build, test and validate

Official builds run in Docker (the Go toolchain and golangci-lint are pinned in the
`Dockerfile`):

```bash
make            # default target (ci): build + validate + test, as in GitHub Actions
make build      # build the binaries into ./bin (linux and darwin, amd64 and arm64)
make validate   # go vet, golangci-lint, go fmt
make test       # run the unit tests in the build container
make package    # build the container image from package/Dockerfile
```

To regenerate the command reference after changing commands (Linux only):

```bash
make build && ./scripts/doc     # rewrites docs/
```

For quick iteration on a developer machine with the Go version from `go.mod`
installed (vendoring is used automatically because `vendor/` exists):

```bash
go build ./...
GOOS=darwin go build ./cmd/...    # the binaries are also released for macOS
go vet ./pkg/utils/...
go test ./pkg/utils/ -run 'TestBuildImageName' -count=1
go test ./pkg/remote/diagnose/... -count=1
```

Always run the smallest relevant test selection first, then the whole package.
`scripts/test` runs every package with `-parallel 1`,
`-race` on amd64, and `-tags=test`. The comment in `scripts/test` says the tests
`mock` shared state, which is why they must not run in parallel.

Before sending a PR run at least: `go build ./...`, `go vet` on touched packages,
`gofmt -l` on touched files, the import check above, and the tests of touched
packages. If you changed a command, also regenerate `docs/`.

## Testing

- Unit tests live next to the code (`*_test.go`). `testify` (`assert`, `require`,
  `suite`, `mock`) is the main toolkit, and the standard `testing` package drives it.
  Follow the style of the surrounding test file.
- Do not call real clusters, nodes, package managers or the network in unit tests.
  Use the mockery mock of `PackageManager`, and keep parsing and decision logic in
  functions that take file content or a root path as an argument (for example
  `parseMountInfo` and `listNvmeSubsystemNQNs` in `exporter_linux.go`) so they can
  be tested with fixtures. See `pkg/local/replica/exporter_linux_test.go` and
  `pkg/local/preflight/packagemanager/binary_test.go` for examples.
- Linux-only tests carry `//go:build linux`, like the code they test.
- Prefer table-driven tests. Cover the success path, error paths and the edge case
  that motivated the change.
- A bug fix should come with a test that fails without the fix. If the fix is not
  unit-testable (for example it needs a real node, SPDK or NVMe), state how it was
  verified in the PR.
- End-to-end behavior is tested in `longhorn/longhorn-tests`, not in this repo.

## Commits and pull requests

- Base branch is `master`. Release branches are `v*`. Do not open backport PRs unless
  asked.
- Commit messages and PR titles follow Conventional Commits and are checked by CI.
  Allowed types: `feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `chore`,
  `vendor`, `build`, `ci`, `revert`, `BREAKING`. Scopes seen in the history include
  `rescue`, `deps` and `vendor`. Example:
  `feat(rescue): support getting and exporting v2 replicas`
- Reference the issue in the commit body as `longhorn/longhorn-1234`. Do not
  write `longhorn/longhorn#1234`, `#1234`, or an issue or PR URL in a commit
  message: GitHub adds an entry to the timeline of the issue or PR for each
  push or rebase of the commit. The PR description keeps the `#` form.
- Sign off commits (`git commit -s`), following the existing history.
- Commits generated by a coding agent must end with a `Co-authored-by:` trailer
  naming the agent and model, with the vendor's noreply email. Example:

  ```text
  Co-authored-by: Claude Opus 5.5 <noreply@anthropic.com>
  ```

  Keep the human author's `Signed-off-by:` line.
- Include the regenerated `docs/` in the same commit as the command change.
- Use the PR template. In "Which issue(s) this PR fixes", write
  `Issue #<number>` or `Issue longhorn/longhorn#<number>`. **Do not** use
  `Fixes`/`Closes` keywords, because they would auto-close the issue before QA.
- PRs targeting `master` get an automatic CodeRabbit review (`.coderabbit.yaml`).
  Titles containing `WIP` or `DO NOT MERGE` are skipped. A PR is merged by Mergify
  after the `Build binaries` check passes and the required maintainer approvals
  (see `.github/mergify.yml`).
- Keep the PR description honest about scope, risk and how it was tested.

## Code review

Act as an expert reviewer for Kubernetes tooling, node-level operations and
storage-focused Go CLIs.

### Workflow

Follow this order strictly. Do not start line-by-line diff review before steps 1-4
are done.

1. Read the PR title and description.
2. Extract linked issue references (`Issue #1234`, `Issue longhorn/longhorn#1234`,
   an issue URL, `fixes/closes/resolves/refs`).
3. Read the linked issue(s) and confirm the problem statement, expected behavior
   and constraints.
4. Read the files modified in the diff and their direct callers/callees to learn
   the existing patterns.
5. Validate the implementation against the issue intent.
6. Perform the detailed code review and testing assessment.

### Source of truth and missing context

- The linked issue is the source of truth for intent.
- No issue linked: report `Missing issue reference`.
- Issue unavailable: report `Issue context unavailable`, perform a partial review
  limited to code correctness, and do not assess issue alignment.
- When context is missing, do not invent assumptions. Ask for it and limit the
  findings accordingly.

### What to check

Prioritize correctness, safety, stability and maintainability over style. Check
consistency with the existing remote/local, `Init`/`Run`/`Cleanup` patterns and flag
scope expansion or refactors unrelated to the issue. Most important first:

- **Correctness and safety:** data loss on a node or volume, running against the
  wrong node, volume or replica, unsafe mounts or device exposure, races, goroutine
  leaks, missing context propagation.
- **Unintended behavior change:** compare old and new code for return values,
  error semantics, flags and defaults, output format and exit code, especially in
  refactors. Say explicitly whether behavior is preserved and whether anything in
  [Compatibility surface](#compatibility-surface) changes.
- **Remote/local consistency:** a new or changed option is wired through the remote
  flag, the env var constant, the DaemonSet env and the local flag. Result structures
  still parse on the remote side.
- **Cleanup and idempotency:** every created resource is removed on success and on
  failure, a re-run after an interrupted run works, and `Cleanup` tolerates partial
  state.
- **Privileges and security:** no broader privileges, host access or RBAC than
  needed, and no secrets in logs or manifests.
- **Portability:** the packages still build on macOS (`_linux`/`_other` pairs), and
  new OS or package manager support does not change existing distributions.
- **Error handling:** no dropped errors, actionable context, `CheckErr` only in
  `cmd/`.
- **Scope:** flag refactors unrelated to the issue, and missing `docs/` updates.
- **Tests:** the fix has a test that would fail without it; edge cases and error
  paths are covered.

Domain details to watch for:

- Waiting: every poll has a timeout, the tolerance fits the task, and pod logs are
  collected before the DaemonSet is deleted.
- Node operations: commands run in the right namespace and use argument lists, not
  shell strings. Paths come from the host mount, not hard-coded assumptions.
- Replicas and volumes: v1 and v2 data engines are both handled or explicitly
  rejected, and read-only or exclusive access assumptions are kept.

### Output format

Return the review in this order:

1. **Context Check**
2. **Issue Alignment**, one of:
   - `Fully aligned`: the implementation matches the linked issue intent and constraints.
   - `Partially aligned`: it addresses part of the intent but leaves meaningful gaps.
   - `Not aligned`: it does not solve the issue or conflicts with its intent.
   - `Unable to verify`: issue context is missing or unavailable.
3. **Key Findings**, ordered by severity:
   - Critical: correctness bugs, data loss risk, unsafe node operations, races.
   - Major: regression risk, missing error handling, leaked resources, privilege
     widening, compatibility breaks.
   - Minor: maintainability issues, inconsistent patterns, suboptimal logic.
   - Informational: style and naming, reported last and briefly.
4. **Architectural and Logic Assessment**
5. **Testing Status**

Example (illustrative, not a real PR):

```text
1. Context Check
The PR description references Issue longhorn/longhorn#4567 (export replica leaves a
mounted device behind when the command is interrupted). The PR changes
pkg/local/replica/exporter_linux.go and pkg/remote/replica/exporter.go.

2. Issue Alignment
Partially aligned: the local exporter unmounts on failure, but the remote Cleanup
still deletes the DaemonSet before the local cleanup finished.

3. Key Findings
- Critical: pkg/remote/replica/exporter.go Cleanup - the DaemonSet is deleted without
  waiting for local cleanup, so the mount can stay on the node.
- Major: cmd/remote/subcmd/export.go - the new --timeout flag has no matching env
  var, so the local side ignores it.
- Minor: exporter_linux_test.go - the new test uses the real /proc.

4. Architectural and Logic Assessment
- Follows the existing Init/Run/Cleanup pattern and keeps CheckErr in cmd/.
- docs/longhornctl_export_replica.md is not regenerated.

5. Testing Status
- A unit test covers the unmount-on-failure path.
- Missing: a test for Cleanup after an interrupted run, as described in the issue.
```

### Behavioral constraints

- Begin findings with the most severe issue found, not with style or lint feedback.
- Justify each correctness or safety assessment with a specific reason tied to the
  code or the linked issue.
- Claim issue resolution only after citing the issue requirement and the code that
  satisfies it.
- Do not report issues that `gofmt`, `go vet` or `golangci-lint` already catch.

## Security

- Never commit secrets, tokens, kubeconfigs or registry credentia
