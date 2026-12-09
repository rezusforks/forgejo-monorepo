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
release tags only when the repository secret `NPM_PUBLISH_TOKEN` exists.
Two things must come from a human, since they are account actions:

1. create the `rezusforks` npm organization;
2. create an npm automation token for it and add it as the `NPM_PUBLISH_TOKEN`
   repository secret (a `NPM_ORG` repo variable may pin `rezusforks` if the org
   name differs from the npm publisher id).

Until then nothing is published and no workflow step fires.

## MCP registry listing

`mcp-registry/fj.json` is the server entry for the official MCP registry
(`registry.modelcontextprotocol.io`): name `fj`, npm `packageCoordinates`,
`serverInfo`. Submission is an out-of-band act against the registry
(`npx @modelcontextprotocol/inspector`/their publisher CLI), so the entry
lives here as the reviewable artifact; the same workflow validates it
against the registry schema on every release.
