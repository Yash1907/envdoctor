# envdoctor

Envdoctor finds missing, potentially unused, duplicate, and inconsistent environment variable declarations before they cause a deployment surprise.

Run it with zero configuration. The scan is read-only unless you pass `--sync-example`, never executes project code, and never prints environment variable values.

![envdoctor terminal output on full-stack-fastapi-template](docs/demo.svg)

## Quickstart

After installing envdoctor, run this from the project you want to check.

```sh
envdoctor --format table
```

```text
SEVERITY  KIND                NAME          LOCATION          DETAIL
error     missing             DATABASE_URL  "app/config.ts":8  no declaration found
warning   potentially-unused  LEGACY_PORT   ".env.example":4  no literal read found
warning   drift               API_PORT      "compose.yml":9   default differs from ".env.example":2
```

## Install

**From a checkout** with Go 1.22 or later, run `go install .` in the envdoctor repository. Make sure your Go binary directory is on `PATH`. To build a binary in the checkout, run `go build .` and launch `./envdoctor` or `.\envdoctor.exe` on Windows.

**From a published release**, download the GoReleaser archive for Linux, macOS, or Windows and your CPU architecture (amd64 or arm64). Verify it against `checksums.txt`, extract it, and put the binary on `PATH`.

**Homebrew.** Once `v0.1.0` and the tap are published, run `brew install Yash1907/tap/envdoctor`.

**Pre-commit.** Add the following to `.pre-commit-config.yaml`, then run `pre-commit install`. Replace the example repository and tag with the published coordinates. The hook scans the repository root on every invocation.

```yaml
repos:
  - repo: https://github.com/Yash1907/envdoctor
    rev: v0.1.0
    hooks:
      - id: envdoctor
```

**GitHub Actions.** In a job that has already checked out your project, add the composite action. Replace the example repository and tag with the published coordinates. The action defaults to GitHub annotations.

```yaml
- uses: Yash1907/envdoctor@v0.1.0
  with:
    path: .
    format: github
    ignore: LEGACY_PORT
```

The action also accepts `config` for an explicit configuration file. Paths are relative to the caller's workspace.

## Command line

`envdoctor [flags] [directory]` scans the current directory when you omit the directory. Put flags before the directory.

| Flag | Behavior |
| --- | --- |
| `--format text\|table\|json\|github\|sarif` | Select output format. Defaults to `text`. `sarif` emits SARIF 2.1.0 with zero secret values or source snippets. |
| `--scope global\|package` | `global` (default) pools declarations across the root. `package` isolates each package (`package.json`, `pyproject.toml`, `go.mod`, `Cargo.toml`) while sharing root-level defaults. |
| `--sync-example` | Opt-in write mode: append missing variable names as empty `KEY=` placeholders to `.env.example` (preserving CRLF/LF). Never reads or copies values. Skipped on incomplete scans. |
| `--no-color` | Disable ANSI colors in terminal tables. The `NO_COLOR` environment variable also disables colors. |
| `--ci` | Disable ANSI colors for CI logs. Findings exit with code 1 in regular and CI runs. |
| `--ignore NAME1,NAME2` | Ignore findings for these names. Repeat the flag to add more names. |
| `--skip-tests` | Skip `test/`, `tests/`, and `__tests__/` directories at any depth and source files matching `*_test.go`, `*.test.*`, or `*.spec.*`. |
| `--config path` | Read a JSON config file. Defaults to `.envdoctor.json` in the scan root when present. An explicit relative path is resolved from the working directory. |
| `--version` | Print the version and exit. |

| Exit code | Meaning |
| --- | --- |
| 0 | No findings, help, or version output |
| 1 | One or more errors or warnings |
| 2 | Invalid usage, read or configuration error, invalid infrastructure YAML, or incomplete analysis |

## Inline ignores

Suppress specific false positives directly in source, dotenv, Docker, Compose, or workflow files. Put the comment on the same line, or on its own line immediately above:

```ts
// envdoctor:ignore LEGACY_PORT,DEBUG
const port = process.env.LEGACY_PORT
```

```py
# envdoctor:ignore
value = os.getenv("RUNTIME_ONLY")
```

Use `# envdoctor:ignore` for Python, dotenv, Docker, Compose, and GitHub Actions YAML, and `// envdoctor:ignore` for Go, JavaScript, and TypeScript. A trailing comment only affects its own line.

## What it scans

| Files | Recognized inputs |
| --- | --- |
| Dotenv | `.env`, `.env.example`, `.env.local`, `.env.development`, `.env.production`, `.env.test`, `.env.*.example`, and `.env.sample`. Repeated declarations in a file produce a warning. |
| JavaScript and TypeScript | Pure-Go tree-sitter parsers for JS, JSX, TS, and TSX. Finds literal property and bracket reads on `process.env`, including `global` and `globalThis`, and `import.meta.env`. Follows local aliases and object destructuring, including renamed, nested, and defaulted bindings. JSX and template expressions are scanned as code. |
| Python | A pure-Go tree-sitter parser finds literal reads via `os.getenv`, `os.environ.get`, and `os.environ[...]`. It follows `import os` and `from os import getenv, environ` aliases, respects function-local shadowing, and scans f-string replacement expressions. |
| Go | Literal reads via `os.Getenv` and `os.LookupEnv`, including named imports of `os`. |
| Docker | `ENV` and `ARG` declarations and interpolations (including fallback/alternate operators) in `Dockerfile`, `Dockerfile.*`, and `*.Dockerfile`. |
| Compose | Service `environment` mappings (including explicit empty values) and lists in `compose.yml`, `compose.yaml`, `docker-compose.yml`, and `docker-compose.yaml`. |
| GitHub Actions | Workflow-, job-, and step-level `env` scopes plus direct `secrets.NAME`, `vars.NAME`, and `env.NAME` expressions in workflow YAML. Exact `secrets.GITHUB_TOKEN` and built-in `GITHUB_*`/`RUNNER_*` `env` variables are exempted. |

The scanner skips symlinks and common dependency and build directories. A matching file larger than 2 MiB is skipped and makes the scan incomplete (exit 2). Drift compares HMAC-SHA256 fingerprints of literal defaults across `.env.example`, Dockerfiles, and Compose; local `.env` values are excluded from drift and never retained in raw form.

These exact names are exempt from `missing` findings: `PATH`, `HOME`, `USER`, `SHELL`, `PWD`, `TERM`, `TMPDIR`, `TEMP`, `TMP`, `CI`, `NODE_ENV`, `GITHUB_STEP_SUMMARY`, `GITHUB_ACTIONS`, `GITHUB_ENV`, `GITHUB_OUTPUT`, `GITHUB_PATH`, `GITHUB_WORKSPACE`, `GITHUB_SHA`, `GITHUB_REF`, `GITHUB_REPOSITORY`, and `GITHUB_RUN_ID`.

The runtime consumes `PYTHONUNBUFFERED`, `PYTHONDONTWRITEBYTECODE`, `UV_COMPILE_BYTECODE`, and `UV_LINK_MODE` directly, so these names are exempt from `potentially-unused`. Drift and duplicate checks still apply to explicitly declared names.

## Configuration

Place this in `.envdoctor.json` at the scan root. List directories and extra dotenv files by basename or by path relative to the scan root.

```json
{
  "ignore": ["LEGACY_PORT"],
  "skip_dirs": ["generated", "docs/fixtures"],
  "extra_env_files": ["config/runtime.env"]
}
```

## Limits

- JavaScript, TypeScript, and Python alias tracking is local to each file. The scanner follows straight-line assignments and lexical scopes. Aliases that depend on control flow, wrapper calls, or imports across files can affect results.
- Recognized dynamic access suppresses potentially unused findings while still reporting known missing literals. Syntax errors in JavaScript, TypeScript, Python, or Go, unresolved environment keys inside Python f-strings, oversized files, and cyclic or unresolvable YAML merges make the scan incomplete (exit 2) and block `--sync-example`. The scanner still reports literal reads it can recover from a malformed file.
- The scanner has limited coverage of complex Docker syntax, advanced shell expansions, and shell scripts. Other runtime-injected names may appear as missing unless declared or ignored. Treat potentially unused findings as leads to verify before removing declarations.

See the [security policy](SECURITY.md) for private reporting instructions.
