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

## Publishing

Publishing runs on release tags (`.github/workflows/publish-npm.yml`) via
**OIDC trusted publishing only** — the workflow holds no npm secret. npm
exchanges the Actions OIDC credential for a short-lived publish credential,
bound per package on npmjs.com (Settings → Trusted publisher → GitHub
Actions: `rezusforks/forgejo-monorepo`, workflow `publish-npm.yml`, no
environment, allowed action **npm publish** — configs created after Sep 2026
default to stage-only, so the action must be checked explicitly). Requires
npm ≥ 11.5.1 (the workflow runs node 24). Provenance attestations are
attached automatically (visible as `dist.attestations` in each packument;
first validated on v17.0.4-rezus.7). A fresh config must see a successful
publish within 2 days or it expires.

The one-time bootstrap of the five package names (2026-12-20) could not run
in CI: npm denies new-package publishes to CI tokens outright, and is
retiring bypass-2FA tokens from publishing entirely (403 on `npm stage`,
404 on new-package `npm publish`; gh.io/npm-gat-bypass2fa-deprecation). It
ran through npm's staged-publishing flow instead: `npm stage publish` from a
logged-in session (no OTP per package), then a batch **Approve** with one
2FA challenge on npmjs.com. Any future NEW package name needs the same
stage + approve treatment; releases of the existing five are fully
automated.

### Why five packages

`fj-mcp` is a compiled Go binary, so universal Node alone doesn't ship it.
npm's standard for native code is optionalDependencies platform packages:
the meta package is pure JS and declares the four `@rezusforks/fj-mcp-*`
packages as optionalDependencies; npm reads their `os`/`arch` fields and
installs only the one matching the machine, with zero lifecycle scripts.
This is the same shape as esbuild, rollup, @swc/core, Biome and
tailwind oxide. The binaries are static (CGO off), so — unlike
esbuild/rollup — no gnu/musl libc split is needed. Windows has no npm
platform package; Windows users take the release `.zip` asset.

### dist-tag

Every published version is prerelease-shaped (`17.0.4-rezus.N`), and npm
refuses to point `latest` at a prerelease — all publishes carry the
`rezus` dist-tag, which is the de-facto latest. (The stage bootstrap also
left npm's `0.0.0-stage` placeholder under `latest` on all five packages;
harmless — bare installs are not a documented path.) Install with:

    npm i @rezusforks/fj-mcp@rezus


## MCP registry listing

`mcp-registry/fj.json` is the server entry for the official MCP registry
(`registry.modelcontextprotocol.io`): name `fj`, npm `packageCoordinates`,
`serverInfo`. Submission is an out-of-band act against the registry
(`npx @modelcontextprotocol/inspector`/their publisher CLI), so the entry
lives here as the reviewable artifact; the same workflow validates it
against the registry schema on every release.
