#!/usr/bin/env node
// fj-mcp npm launcher (issue #215): npx is the de-facto stdio MCP launch
// path. Resolution order: a fj-mcp already on PATH wins (a source checkout
// or a manual install), then the platform package this meta package
// depends on optionally. The binary speaks MCP over stdio — the child
// inherits our stdio verbatim and this process waits on it.
'use strict';

const { execFileSync } = require('child_process');
const path = require('path');
const fs = require('fs');

function fromPath() {
  try {
    const out = execFileSync('fj-mcp', ['--version'], { encoding: 'utf8' });
    return 'fj-mcp';
  } catch {
    return null;
  }
}

function fromPlatformPackage() {
  const plat = `${process.platform}-${process.arch}`;
  const pkg = `@rezusforks/fj-mcp-${plat}`;
  const candidate = path.join(__dirname, 'node_modules', pkg, 'fj-mcp');
  if (fs.existsSync(candidate)) return candidate;
  // npm hoists optional deps to the meta package's node_modules only when
  // no conflict; the platform package installs it next to the shim in the
  // same tree either way, so fall back to a broad search.
  let dir = __dirname;
  for (let i = 0; i < 6 && dir !== path.parse(dir).root; i++) {
    const c = path.join(dir, 'node_modules', pkg, 'fj-mcp');
    if (fs.existsSync(c)) return c;
    dir = path.dirname(dir);
  }
  return null;
}

const bin = fromPath() || fromPlatformPackage();
if (!bin) {
  console.error(
    'fj-mcp: no binary found. The platform package @rezusforks/fj-mcp-' +
      `${process.platform}-${process.arch} is not published for this ` +
      'platform, or the install was skipped (--no-optional). Install a ' +
      'release binary manually: https://github.com/rezusforks/forgejo-monorepo/releases'
  );
  process.exit(1);
}

const [/*node*/, /*bin.js*/, ...args] = process.argv;
try {
  execFileSync(bin, args, { stdio: 'inherit' });
} catch (e) {
  process.exit(e.status ?? 1);
}
