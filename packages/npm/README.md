# npm distribution of fj-mcp (issue #215)

`npx` is the de-facto stdio MCP launch path — every public MCP server ships
this way, and MCP client configs are written as a command + args. The fork
builds the `fj-mcp` binary in CI already (release assets, PR #217); this
package makes it installable without a Go toolchain.

## Coordinates

| Package | Role |
|---|---|
| `@rezusforks/fj-mcp` | meta package: the `bin.js` shim + optional platform deps |
| `@rezusforks/fj-mcp-<platform>-<arch>` | one compiled release binary per target (`linux-amd64`, `linux-arm64`, `darwin-amd64`, `darwin-arm64`) |

Launch:

```console
npx -y @rezusforks/fj-mcp --host git.rezus.cloud
```

The shim prefers a `fj-mcp` already on `PATH` (a release-binary install), then
the platform package's binary. Windows has no npm platform package here —
Windows users take the release `.zip` asset.

## Publishing (USER prerequisite)

Publishing is wired but inert: `.github/workflows/publish-npm.yml` runs on
release tags only when the repository secret `NPM_ACCESS_TOKEN` exists (it mirrors
the same-named Bitwarden Secrets Manager key). One thing must come from a human,
since it is an account action:

1. an npm token for the account that will own the scope, added as the
   `NPM_ACCESS_TOKEN` repository secret. It must be a token that **bypasses
   2FA**: npm refuses publishes with a 2FA-gated token (it fails with `EOTP`,
   raised only at publish time — `npm whoami` still passes with such a token,
   so the gate cannot pre-check it).

Whether the `@rezusforks` scope must be created before the first publish could
not be confirmed here: the token that exists today is 2FA-gated, so npm stopped
the publish with `EOTP` before any scope/org check was reached. npm's own
documentation for organization-scoped packages describes publishing as an
*organization member* action, so treat "create the scope" as a step to attempt,
not an assumption to rely on — the publish attempt itself is the arbiter.

## MCP registry listing

`mcp-registry/fj.json` is the server entry for the official MCP registry
(`registry.modelcontextprotocol.io`): name `fj`, npm `packageCoordinates`,
`serverInfo`. Submission is an out-of-band act against the registry
(`npx @modelcontextprotocol/inspector`/their publisher CLI), so the entry
lives here as the reviewable artifact; the same workflow validates it
against the registry schema on every release.
