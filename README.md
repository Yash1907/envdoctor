# envdoctor

Envdoctor finds missing, potentially unused, duplicate, and inconsistent environment variable declarations before they cause a deployment surprise.

Run it with zero configuration. The scan is read-only, never executes project code, and never prints environment variable values.

## Quickstart

After installing envdoctor, run this from the project you want to check.

```sh
envdoctor --format table
```

```text
SEVERITY  KIND                NAME          LOCATION          DETAIL
error     missing             DATABASE_URL  "app/config.ts":8  no declaration found
warning   potentially-unused  LEGACY_PORT   ".env.example":4  no literal read found
```

## Install

**From a checkout** with Go 1.22 or later, run `go install .` in the envdoctor repository. Make sure your Go binary directory is on `PATH`. To build a binary in the checkout, run `go build .` and launch `./envdoctor` or `.\envdoctor.exe` on Windows.

**From a published release**, download the GoReleaser archive for Linux, macOS, or Windows and your CPU architecture (amd64 or arm64). Verify it against `checksums.txt`, extract it, and put the binary on `PATH`.

**Pre-commit.** Add the following to `.pre-commit-config.yaml`, then run `pre-commit install`. Replace the example repository and tag with the published coordinates. The hook scans the repository root on every invocation.

```yaml
repos:
  - repo: https://github.com/OWNER/REPOSITORY
    rev: RELEASE_TAG
    hooks:
      - id: envdoctor
```

**GitHub Actions.** In a job that has already checked out your project, add the composite action. Replace the example repository and tag with the published coordinates. The action defaults to GitHub annotations.

```yaml
- uses: OWNER/REPOSITORY@RELEASE_TAG
  with:
    path: .
    format: github
    ignore: LEGACY_PORT
```

The action also accepts `config` for an explicit configuration file. Paths are relative to the caller’s workspace.

## Command line

`envdoctor [flags] [directory]` scans the current directory when you omit the directory. Put flags before the directory.

| Flag | Behavior |
| --- | --- |
| `--format text\|table\|json\|github` | Select output format. Defaults to `text`. |
| `--no-color` | Disable ANSI colors in terminal tables. The `NO_COLOR` environment variable also disables colors. |
| `--ci` | Disable ANSI colors for CI logs. Findings exit with code 1 in regular and CI runs. |
| `--ignore NAME1,NAME2` | Ignore findings for these names. Repeat the flag to add more names. |
| `--config path` | Read a JSON config file. Defaults to `.envdoctor.json` in the scan root when present. An explicit relative path is resolved from the working directory. |
| `--version` | Print the version and exit. |

| Exit code | Meaning |
| --- | --- |
| 0 | No findings, help, or version output |
| 1 | One or more errors or warnings |
| 2 | Invalid usage, read or configuration error, invalid infrastructure YAML, or incomplete analysis |

## What it scans

| Files | Recognized inputs |
| --- | --- |
| Dotenv | `.env`, `.env.example`, `.env.local`, `.env.development`, `.env.production`, `.env.test`, `.env.*.example`, and `.env.sample`. Repeated declarations in a file produce a warning. |
| JavaScript and TypeScript | Literal property and bracket reads on `process.env` and `import.meta.env`. |
| Python | Literal reads via `os.getenv`, `os.environ.get`, and `os.environ[...]`. |
| Go | Literal reads via `os.Getenv` and `os.LookupEnv`, including named imports of `os`. |
| Docker | `ENV` and `ARG` declarations and simple interpolations in `Dockerfile`, `Dockerfile.*`, and `*.Dockerfile`. |
| Compose | Service `environment` mappings and lists in `compose.yml`, `compose.yaml`, `docker-compose.yml`, and `docker-compose.yaml`. |
| GitHub Actions | Workflow-, job-, and step-level `env` scopes plus direct `secrets.NAME`, `vars.NAME`, and `env.NAME` expressions in workflow YAML. |

The recursive scan pools dotenv, Docker, and Compose declarations within the scan root. An example declaration satisfies a source reference. GitHub Actions `env` lookups use their own workflow, job, and step scopes. The scanner skips symlinks and common dependency and build directories. A matching file larger than 2 MiB is skipped and makes the scan incomplete.

Drift compares supported literal defaults across `.env.example`, Dockerfiles, and Compose. Local `.env` values are excluded from drift.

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

- JavaScript, TypeScript, and Python use token matching. Aliases, wrappers, complex assignment targets, JSX, and shadowed names can affect results.
- Recognized dynamic access suppresses potentially unused findings. The scanner still reports known missing literals. Python formatted string bodies are skipped, with exit code 2 to flag incomplete analysis.
- YAML aliases and merges are resolved within depth and size limits. Cycles and merges the scanner cannot resolve make the scan incomplete. Complex Docker syntax, advanced expansion operators, shell reads, and environment variables injected at runtime can fall outside the scan. Treat potentially unused findings as leads to verify before removing declarations.

See the [security policy](SECURITY.md) for private reporting instructions.
