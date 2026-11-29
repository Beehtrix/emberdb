# Contributing to emberdb

Thanks for taking the time. emberdb is meant to be read as much as run, so a
good change is one that keeps the code easy to follow.

## Getting started

You need Go 1.21 or newer and nothing else.

    git clone https://github.com/retgere5/emberdb
    cd emberdb
    go test ./...

On Linux and macOS, run the tests with the race detector too:

    go test ./... -race

`go test ./... -short` runs a lighter version of the crash tests, which is
handy while you work.

## What a change needs

- A test that fails without the change and passes with it. For a bug, the
  test should reproduce the bug.
- `gofmt` and `go vet ./...` clean, and `go test ./...` green.
- If it touches the pager, the B+tree, the log or recovery, the crash tests in
  `pkg/db` must stay green. They are the project's main safety net.
- No dependencies outside the standard library.
- Plain ASCII in code, comments and docs.
- One change per pull request, with a commit message that says what changed
  and why.

## Where to start

Issues labelled "good first issue" are small and self-contained. If you want
to work on something bigger, please open an issue first, so we can agree on
the approach before you write the code.

## Reporting a bug

Include the commit or version, your OS and Go version, and what you did. A
failing test is the best bug report there is.

## Scope

Some things are left out on purpose; see "Deliberately out of scope" in the
README. If you think one of them should come in, an issue is the place to make
the case.
