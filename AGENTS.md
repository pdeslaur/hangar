# AGENTS.md

How to build, check and change this repository. What each service does is in the
[README](README.md) and in the service's own README.

## Layout

There is one Go module, at the Go version [`go.mod`](go.mod) names.

| Path | Holds |
|---|---|
| `cmd/<service>/` | A service's command and its README. Every command is built into an image. |
| `internal/` | The services' packages, some of them shared. |
| [`.chainguard/ci/go.yaml`](.chainguard/ci/go.yaml) | The checks pull requests must pass. |
| [`.chainguard/ci/env/`](.chainguard/ci/env) | The packages and variables those checks run with. |
| [`.github/workflows/build.yaml`](.github/workflows/build.yaml) | Builds, publishes and signs the images. It doesn't check pull requests. |
| [`.ko.yaml`](.ko.yaml) | The images' base images, platforms and build flags. |

The README's table lists every service: add new ones to it.

## Checks

Chainguard Checks runs these on every pull request, not GitHub Actions. Run them
from the repository's root.

[`.chainguard/ci/go.yaml`](.chainguard/ci/go.yaml) is the source of truth. The
commands and tool versions below are copied from it, and nothing updates them:
when they differ, follow `go.yaml` and correct this file. A pull request that
changes a check there updates it here too.

| Check | Command |
|---|---|
| `gofmt` | `gofmt -l .` |
| `tidy` | `go mod tidy -diff` |
| `vet` | `go vet ./...` |
| `staticcheck` | `go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...` |
| `gopls` | `go run golang.org/x/tools/gopls@v0.24.0 check $(git ls-files '*.go')` |
| `govulncheck` | `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...` |
| `test` | See [Tests](#tests). |
| `ko` | See [Images](#images). |

`gofmt` and `gopls` exit zero even when they find something. CI fails if they
print anything, so read their output, not their exit status. `go run` can print
download progress to stderr, which doesn't count.

CI also sets `GOFLAGS=-tags=goolm`. You don't need it: mautrix uses goolm, its
olm in Go, unless the `libolm` tag is set.

## Tests

```sh
go test -race $(go list ./... | grep -v '/internal/relay$')
go test ./internal/relay
```

`internal/relay` is tested without the race detector because mautrix's
OlmMachine races on its cross-signing key cache. The race detector needs a C
toolchain.

Some tests run a real server with docker. Each is skipped unless its variable
names an image. CI sets all three, so set them before the commands above to run
everything it does:

```sh
export TUWUNEL_IMAGE=ghcr.io/matrix-construct/tuwunel:latest
export JELLYFIN_IMAGE=lscr.io/linuxserver/jellyfin:latest
export HOMEASSISTANT_IMAGE=ghcr.io/home-assistant/home-assistant:stable
```

- `JELLYFIN_IMAGE` must be a linuxserver.io Jellyfin image.
- Jellyfin's data goes in the tests' temporary directories. If `/tmp` is small,
  set `TMPDIR=/var/tmp`, as CI does.
- Use your own docker daemon. `ci/dockerd.sh` is only for CI's VM: it mounts
  filesystems and changes cgroups.

Tests use the standard library's `testing`, without an assertion library.

## Images

[ko](https://ko.build) builds the images, so there are no Dockerfiles. The `ko`
check builds every command for `linux/amd64` and pushes nothing. With ko
installed:

```sh
KO_DOCKER_REPO=ghcr.io/pdeslaur \
    ko build --push=false --platform=linux/amd64 --base-import-paths $(go list ./cmd/...)
```

The [build workflow](.github/workflows/build.yaml) publishes the images. It runs:

- on pushes to `main`, for the commands the push affects;
- daily, for every command, to pick up base image fixes;
- by hand, for every command.

It builds with `-buildvcs=false`, so the binaries don't hold the commit they're
built from. An image's digest then changes only when its code, dependencies, Go
or base image do, and a digest already signed isn't signed again.

## Dependency updates

[Renovate](https://github.com/pdeslaur/renovate) checks for Go module and GitHub
Actions updates daily. Its pull requests merge themselves once the required
checks pass. It doesn't update the tool versions in `go.yaml` or in this file.
