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

Publishing runs on release tags (`.github/workflows/publish-npm.yml`), two
authentication paths, in order:

1. **Trusted publishing (OIDC)** — the target state. npm exchanges the
   workflow's OIDC credential for a short-lived publish credential; no secret
   exists to leak or rotate, and provenance attestations are published
   automatically. Enabled per package on npmjs.com (Settings → Trusted
   publisher → GitHub Actions: `rezusforks/forgejo-monorepo`, workflow
   `publish-npm.yml`, allowed action **npm publish** — new configs default to
   stage-only). Requires npm ≥ 11.5.1 (the workflow runs node 24), and a
   fresh config must see a successful publish within 2 days or it expires.
2. `REZUSFORKS_NPM_ACCESS_TOKEN` repository secret (mirrors the same-named Bitwarden
   Secrets Manager key) — the bootstrap path while the packages do not exist
   yet (a trusted publisher is configured on an existing package, so the
   very first publish cannot be OIDC) and the fallback until the configs
   validate. The token must bypass 2FA: npm refuses CI publishes with a
   2FA-gated token (`EOTP`, raised only at publish time — `npm whoami` still
   passes with such a token, so the gate cannot pre-check it), and by
   January 2027 even bypass tokens lose direct publish. After the first
   OIDC-validated release, revoke it.

The `@rezusforks` scope must exist on npmjs.com before the first publish.
Until a working path is in place nothing is published and the gate fails
loudly with a readable message.

### dist-tag

Every published version is prerelease-shaped (`17.0.4-rezus.N`), and npm
refuses to point `latest` at a prerelease — all publishes carry the
`rezus` dist-tag. Install with:

    npm i @rezusforks/fj-mcp@rezus


## MCP registry listing

`mcp-registry/fj.json` is the server entry for the official MCP registry
(`registry.modelcontextprotocol.io`): name `fj`, npm `packageCoordinates`,
`serverInfo`. Submission is an out-of-band act against the registry
(`npx @modelcontextprotocol/inspector`/their publisher CLI), so the entry
lives here as the reviewable artifact; the same workflow validates it
against the registry schema on every release.
