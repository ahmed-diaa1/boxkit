# boxkit

The [boxtriage](https://github.com/ahmed-diaa1/boxtriage) tool set answers six
questions about a bundle, and each answer has its own command:

| question | tool |
| --- | --- |
| what happened, in order | [boxline](https://github.com/ahmed-diaa1/boxline) |
| what starts by itself | [persist](https://github.com/ahmed-diaa1/persist) |
| what the collection could not see | [gaps](https://github.com/ahmed-diaa1/gaps) |
| which sockets are reachable off the host | [exposed](https://github.com/ahmed-diaa1/exposed) |
| who can become root, and through what | [privmap](https://github.com/ahmed-diaa1/privmap) |
| which host in a fleet is unlike the rest | [oddbox](https://github.com/ahmed-diaa1/oddbox) |

Each one is worth running on its own. None of them is the picture. boxkit runs
them in a fixed order and puts the answers in one place, in text and in JSON.

**boxkit is a runner, not a rewrite.** It executes those tools as they are. It
does not re-implement their parsing, it does not know what a socket line looks
like, and when one of them is not installed it says so instead of quietly
dropping a section.

## A real run

The tools below were built from their own repositories, put on `PATH` through
`-bin`, and run against a bundle collected on the machine this was written on:

```
$ boxkit -bin /tmp/bin /tmp/case.tar.gz
boxkit 0.1.0
bundle  /tmp/case.tar.gz  host modal  collected 2026-12-27T10:23:12Z
tools   all 6 found

== timeline  (boxline)
238 events in time order

== persistence  (persist)
48 entries that start by themselves

== gaps  (gaps)
16 gaps, 11 of 16 checks answered

== exposed  (exposed)
1 socket listening

== rootpaths  (privmap)
1 path to root

== fleet  (oddbox)
skipped: 1 bundle: a fleet comparison needs three or more

every section is one of the tools in this set, run as it is. Run one on its own
for the full output: boxline, persist, gaps, exposed, privmap, oddbox.
```

One page: what happened, what is installed to keep happening, what the
collection could not see, what is listening, who can become root. The last
section is skipped with a reason, because a fleet comparison of one bundle is
not a comparison.

## One JSON object

```
$ boxkit -json -bin /tmp/bin case.tar.gz
```

```json
{
  "tool": "boxkit",
  "version": "0.1.0",
  "bundles": [{"path": "case.tar.gz", "host": "modal", "collected": "2026-12-27T10:23:12Z"}],
  "tools": [{"name": "boxline", "found": true, "path": "/tmp/bin/boxline", "for": "what happened, in order"}],
  "sections": [
    {"name": "timeline", "tool": "boxline", "bundle": "case.tar.gz", "state": "ok", "data": {"events": []}},
    {"name": "fleet", "tool": "oddbox", "state": "skipped", "error": "1 bundle: a fleet comparison needs three or more"}
  ]
}
```

`data` is the tool's own JSON, unchanged. boxkit adds the section name, which
bundle it was about, and whether the tool actually ran. Anything that consumes
the report can read a section exactly as it would read the tool.

## When a tool is missing

```
$ boxkit -bin /tmp/bin-without-gaps case.tar.gz
boxkit 0.1.0
bundle  /tmp/case.tar.gz  host modal  collected 2026-12-27T10:23:12Z
tools   missing: gaps

== gaps  (gaps)
not run: gaps is not installed, so this section is empty
```

A missing tool is a line in the report and an entry in the JSON
(`"state": "missing"`), never a section that silently disappears. The same
goes for a tool that fails: its own error is carried into the section and the
rest of the report still happens.

```
== rootpaths  (privmap)
failed: cannot read the bundle
```

That matters more than it looks. A report that is missing its weakest section
reads like a clean host.

## What boxkit does not do

- **It does not check the bundle.** Every tool it runs re-hashes the bundle
  against its manifest before reading a line, and refuses one that was edited.
  Running that check a seventh time would be a second opinion nobody asked for.
- **It does not merge the answers.** There is no combined "risk score", because
  a number that adds a skipped check to an open port is a number that means
  nothing. The sections sit next to each other, which is the whole idea.
- **It does not read the tools' text output.** In JSON mode it keeps their JSON
  as-is; in text mode it prints one summary line per section and points at the
  tool for the detail.
- **It does not know what a fleet is.** Three bundles or more, which is oddbox's
  own rule; below that the section says so.

## Flags and exit codes

```
-json        one JSON object holding every tool's answer
-bin DIR     where to look for the tools (default: PATH)
-only NAME   only this section, repeatable: timeline, persistence, gaps,
             exposed, rootpaths, fleet
-list        print the sections and the tool behind each
```

| exit | meaning |
| --- | --- |
| 0 | the report was produced, whatever it says |
| 2 | a bundle could not be read, or the command line did not make sense |

A tool that is missing or fails does not change the exit code: the report says
so in the section, and a nightly run that fails because one tool is not
installed would be a nightly run nobody keeps.

## Building and testing

```
go build -o boxkit .
go test ./...
```

Standard library only. Go 1.22 or newer. The tools themselves are separate
programs and are not vendored here.

The tests give boxkit fake tools, because the way to test a runner is to give it
programs whose answers are known: every tool runs once per bundle, a missing
tool becomes a `missing` section and a line in the tool list, a tool that exits
non-zero carries its own error and does not stop the sections after it, a tool
that answers with something that is not JSON is a failed section rather than a
crash, the fleet section appears only at three bundles, each tool is handed the
bundle path and `-json`, `-only` narrows the report and rejects a section that
does not exist, the text report says what each section found, and a file that is
not a bundle is a usage error.

## Continuous integration

`ci.yml` runs `gofmt`, `go vet`, `go test` and a build. It sits outside
`.github/workflows/` because the token that publishes these repositories cannot
create workflow files, and GitHub rejects the whole push when one is included:

```
mkdir -p .github/workflows && git mv ci.yml .github/workflows/ci.yml
```

## License

MIT
