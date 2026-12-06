<!-- Title: type(scope): what changes (#[issue]) — squash-merged; the issue closes via "Closes #n" -->

Closes #

## What

<!-- What changes and why; the design the change grounds in (wiki page / ADR / issue). -->

## Tools (fill when the change touches `fj`, `client-go` or `gen/polish.json`)

The generative pattern's check list is §6 of the repo wiki's
[Expose an API feature in `fj`](https://github.com/rezusforks/forgejo-monorepo/wiki/how-to-expose-an-api-feature-in-fj).

- [ ] `bash .github/fork/regen.sh` leaves no drift; generated files committed
- [ ] `go test ./client-go/gen/...` green — every polished command has one test or a stated skip
- [ ] `bash .github/fork/test-delta.sh` green
- [ ] live suite green; the new/changed command's case ran (`-run TestGenerated_Commands/<group>/<name>`)
- [ ] mutation probe: the command broken → its case red → restored
- [ ] the pattern grew? the wiki page and `polish.json`'s `$comment` say so

_The full local suite never runs alongside an in-flight CI job: the runner host is shared._
