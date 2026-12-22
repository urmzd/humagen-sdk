# Contributing

## Prerequisites

- Go 1.26.12+
- [just](https://github.com/casey/just) (optional)
- `GH_TOKEN` for releases

## Getting Started

```bash
git clone git@github.com:urmzd/humagen-sdk.git
cd humagen-sdk
```

## Development

```bash
go vet ./...        # static analysis
go test ./...       # run tests
gofmt -w .          # format
go build ./...      # build
```

### Load and concurrency testing

The stress suite and the `-cpu` benchmarks are opt-in:

```bash
go test -tags stress -race -count=1 -v ./integration/stress/
go test -run '^$' -bench . -cpu 1,4,8 ./...
```

See [docs/guides/load-testing.md](docs/guides/load-testing.md) for the Postgres and live provider options.

## Commit Convention

The `conventional-pre-commit` hook in [the pre-commit configuration](.pre-commit-config.yaml) checks Conventional Commits at the `commit-msg` stage.

```
feat: add new retriever type
fix: correct BM25 scoring edge case
docs: update README examples
```

## Pull Requests

1. Fork and create a feature branch
2. Write tests for new functionality
3. Ensure `go test ./...` passes
4. Open a PR against `main`

## Documentation site

From the repository root, use [uv](https://docs.astral.sh/uv/) to run the pinned generator.

```sh
uvx --from zensical==0.1.2 zensical serve
uvx --from zensical==0.1.2 zensical build
```

The preview command prints its local address. The build writes the static site to `site/`. Edit the Markdown in `docs/` and the navigation in `zensical.toml`.

The SDK uses the Humagen theme at `/brand/`. For a full preview, build the guide in a sibling checkout of [Humagen](https://github.com/urmzd/humagen), copy this build's `site/` directory to its `site/sdk/`, then serve the combined `site/` directory.

Pull requests to `main` build the guide in strict mode. [Humagen's documentation workflow](https://github.com/urmzd/humagen/blob/main/.github/workflows/docs.yml) checks for new SDK commits every 30 minutes and publishes [the SDK guide](https://docs.withhumagen.com/sdk/).
