# Contributing to auto_backup

Thanks for helping improve auto_backup. This project manages backups, credentials, and restore workflows, so changes should be easy to review and conservative in scope.

## Before You Start

- Discuss larger changes in [J2026-dev/auto_backup issues](https://github.com/J2026-dev/auto_backup/issues) before sending a pull request.
- Keep pull requests focused on one problem.
- Do not include real tokens, storage credentials, database files, or private endpoints in issues, logs, screenshots, commits, or tests.
- For security vulnerabilities, follow [SECURITY.md](SECURITY.md) instead of opening a public issue.

## Development Setup

Required tools:

- Go version from `go.mod`
- Linux, Make, Node.js 24 and npm for the Web UI and local builds
- Docker when building the Master image

Useful commands:

```bash
# Go tests
make test

# Frontend dependencies and checks
(cd web && npm ci && npm run build && npm test)

# Binaries
make build-all

# Docker image
make docker-build
```

`make build-master` builds the Web UI before embedding it. A plain `go build` from a clean checkout does not produce the UI assets. Local builds use `VERSION=dev`; reserve release tags for published artifacts. Keep `build/install.sh` and `internal/master/api/assets/install.sh` byte-for-byte identical. See the [release guide](docs/release.md).

## Pull Request Checklist

- Run the relevant tests before submitting.
- Update `README.md`, `README.en.md`, or files under `docs/` when user-facing behavior changes.
- Add or update tests for behavior changes.
- Keep screenshots and generated assets out of the diff unless they are intentionally part of the documentation update.
- Explain operational impact, migration steps, and rollback notes when changing backup, restore, storage, or Agent enrollment behavior.

## Documentation Style

- Prefer precise operational wording over marketing claims.
- Use HTTPS examples for public deployments; mention HTTP only for local or trusted LAN testing.
- Describe trust boundaries explicitly when documenting credentials, encryption, restore, and diagnostics.
- Link only tracked public files from README.
