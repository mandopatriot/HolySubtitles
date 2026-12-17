# Contributing

Thanks for helping. A few things make a change easy to take.

## Start with an issue

For anything bigger than a small fix (a typo, a broken link, a one-line
bug), open an issue first and say what you'd change and why. A bug report
needs the plugin version, the HolyArrs version, your Whisper server and
engine, and the log lines around the problem. Ideas are welcome too.

Security problems don't go in issues: see [SECURITY.md](SECURITY.md) and
use GitHub's private vulnerability reporting.

## Build and test

You need Go (the version in `go.mod`).

```sh
go build .
go vet ./...
go test ./...
```

CI runs `go vet`, `go test -race`, CodeQL and govulncheck on every pull
request, and all of them must pass. Some tests need a real test library or
Whisper server and skip without them; [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)
has the details and the code layout.

The plugin stays pure Go (`CGO_ENABLED=0`; raise a new module in an issue
first), never writes into your Library, and only talks to HolyArrs and
your own Whisper server.

## Pull requests

- One change per pull request, linked to its issue.
- Say what changed, why, and how you tested it (the template asks).
- Add or update tests for what you changed, and the docs when someone
  using the plugin would see the difference: README, `docs/` and the
  manifest's texts.
- A rule that could change a good subtitle needs numbers: what it was
  measured on, and what it got right and wrong.

Pull requests may get an automated code review, and the maintainer
reviews every one. Reply to each comment, and fix it or say why not. Pull
requests are squash-merged.
