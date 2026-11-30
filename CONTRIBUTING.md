# Contributing to tmx (public snapshot)

Thank you for contributing to `tmx`!

`blackcode-ch/tmx-go-public` is an automatic, scrubbed public snapshot of the `tmx` codebase. Outside contributors work entirely within this public repository without needing access to private repositories, private credentials, or internal signing keys.

---

## 1. Prerequisites

- **Go**: `1.26.0` or later (matching [`go.mod`](go.mod), toolchain `go1.26.6`).
- **Node.js & pnpm**: Node `24` and `pnpm` `12.14.0` (matching [`.github/actions/setup/action.yml`](.github/actions/setup/action.yml)).
- **Build tool**: `make` (see [`Makefile`](Makefile)).

---

## 2. Public Build Commands

### Headless binary (Pure Go, no CGO or GUI toolkits)
```sh
# Install UI dependencies and build the static UI dist
pnpm --dir ui install --frozen-lockfile
pnpm --dir ui build

# Build the pure-Go headless binary (CGO_ENABLED=0)
make headless
```
The compiled headless binary is placed at `bin/tmxg` (or `bin/tmxg.exe` on Windows).

### Desktop application
Desktop builds require Wails v2.17.0 (`make tools`) and platform desktop dependencies (WebKitGTK on Linux).
```sh
make tools
make app
```

---

## 3. Testing Commands

### Focused Go Package Tests
Run focused package tests for your area of change:
```sh
go test -count=1 ./internal/api
go test -count=1 ./internal/runner/host
```
On Windows environments:
```sh
go test -tags tmx_ci -count=1 ./internal/runner/host
```

### UI Unit Tests
```sh
pnpm --dir ui test test/*.test.mjs
```

---

## 4. Throwaway State Safety

Local commands must never pollute or conflict with an existing user's local daemon state or database:

- Set a clean temporary directory for `TMXG_HOME`:
  ```sh
  export TMXG_HOME="$(mktemp -d)"
  ```
  (Referenced in [`internal/config/paths.go`](internal/config/paths.go)).
- Use an ephemeral port for testing:
  ```sh
  export TMXG_PORT=0
  ```
  (Referenced in [`internal/config/config.go`](internal/config/config.go)).

---

## 5. Public CI & Pull Request Workflow

1. Fork https://github.com/blackcode-ch/tmx-go-public to your GitHub account.
2. Create a feature branch from the latest public `main`.
3. Open a Pull Request targeting `main`.
4. Tests run on GitHub-hosted runners (`ubuntu-latest`, `windows-latest`, `macos-15`) per [`.github/workflows/ci.yml`](.github/workflows/ci.yml). Maintainers approve public CI runs for first-time contributors.
5. Release binaries in public CI are built unsigned via [`cmd/public-release/main.go`](cmd/public-release/main.go). Signed releases use detached signatures generated outside the public CI pipeline.
# Contributing to tmx-go

Thank you for your interest in contributing to `tmx-go`! This repository is a scrubbed public snapshot.

## Getting Started

1. **Fork and Clone:**
   Fork the public repository (`blackcode-ch/tmx-go-public`) on GitHub, then clone your fork locally.
2. **Branching:**
   Create a new feature or fix branch from `main`.
3. **Pull Requests:**
   Open your pull request directly against public `main`.

## Prerequisites and Toolchain

This repository uses:
- **Go**: Version specified in `go.mod` (e.g., Go 1.26.x).
- **Node.js**: Version 24 (as defined in the checked-in GitHub Actions workflow and setup files).
- **pnpm**: Version 12.14.0 (for UI dependencies and scripts).

Note: Headless Go builds and tests do not require desktop UI prerequisites, whereas building desktop artifacts or running UI tests requires Node.js and pnpm.

## Build and Test Instructions

All commands must be run from a clean checkout. For any tests or builds requiring state, use throwaway local directories (e.g., temporary directories) rather than modifying your real user state.

### 1. Headless Build

To build the Go binaries locally (using throwaway output directories):
```bash
go run ./cmd/public-release -mode build -tag fleet-v0.1.0-rc1 -dir release-dist
```

### 2. Focused Go Test

To run a specific Go test package or focused test case (for example, testing harness detection with temporary state):
```bash
go test -v ./internal/harness/... -run TestClaudeTrustNavigatesToYes
```

### 3. UI Tests and Scripts

To install UI dependencies and build or test the UI frontend:
```bash
pnpm --dir ui install --frozen-lockfile
pnpm --dir ui build
```

## Public CI and Contributions

- **GitHub-Hosted Runners:** Public CI runs entirely on GitHub-hosted runners (such as `ubuntu-latest`).
- **First-Time Contributors:** If you are contributing for the first time, a maintainer may need to approve your workflow run before CI executes.
- **Releases:** Public release workflows (`.github/workflows/release.yml`) are manually dispatched to build unsigned artifacts and verify manifests. Contributors do not need code-signing secrets.
# Contributing to tmx-go

Thank you for your interest in contributing to `tmx-go`! This repository is a scrubbed public snapshot.

## Getting Started

1. **Fork and Clone:**
   Fork the public repository ([blackcode-ch/tmx-go-public](https://github.com/blackcode-ch/tmx-go-public)) on GitHub, then clone your fork locally.
2. **Branching:**
   Create a new feature or fix branch from `main`.
3. **Pull Requests:**
   Open your pull request directly against public `main`. Do not promise private access or describe an unverified private integration process.

## Prerequisites and Toolchain

This repository uses:
- **Go**: Version specified in `go.mod` (Go 1.26.0 or later, toolchain `go1.26.6`).
- **Node.js**: Node 24 (`v24.x`) as defined in the checked-in GitHub Actions setup action ([`.github/actions/setup/action.yml`](.github/actions/setup/action.yml)).
- **pnpm**: Version 12.14.0 (for UI dependencies and scripts).

**Prerequisite Distinction:** Headless Go builds and unit tests require only Go and do not need desktop C libraries or Wails prerequisites. Building desktop app artifacts or running frontend UI tests requires Node.js, pnpm, and platform GUI dependencies (such as WebKitGTK on Linux).

## Build, Test, and Verification Commands

All commands must be run from a clean public checkout. For any command that needs a daemon or state, always use throwaway state to avoid modifying an existing user's state:

```sh
export TMXG_HOME="$(mktemp -d)"
export TMXG_PORT=0
```

### 1. Headless Build

To build the Go binaries locally:
```bash
go run ./cmd/public-release -mode build -tag fleet-v1.0.1 -dir release-dist
```

### 2. Focused Go Test

To run focused Go package tests:
```bash
go test -count=1 ./internal/api
go test -count=1 ./internal/runner/host
```

### 3. UI Tests and Build

To install UI dependencies, run UI tests, and build the frontend bundle:
```bash
pnpm --dir ui install --frozen-lockfile
pnpm --dir ui test test/*.test.mjs
pnpm --dir ui build
```

## Public CI and Contributions

- **GitHub-Hosted Runners:** Public CI runs entirely on GitHub-hosted runners (such as `ubuntu-latest`).
- **First-Time Contributors:** If you are contributing for the first time, a maintainer may need to approve your workflow run before CI executes.
- **Releases:** Public release workflows (`.github/workflows/release.yml`) are manually dispatched to build unsigned build artifacts and verify manifests. Contributors do not need code-signing secrets. Reviewed, signed official releases are separate.
