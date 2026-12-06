// SPDX-License-Identifier: MIT
//
// cmd/fj is the Forgejo CLI binary. It is the `fj` analogue of `cmd/kubectl`:
// it lives in the server (root) module and wires together the in-tree staging
// libraries — the CLI command tree (forgejo.org/fj) and the API client
// (forgejo.org/client-go) it is generated against. See staging/README.md.
package main

import (
	"os"

	fj "forgejo.org/fj/pkg/cmd"
)

func main() {
	// The error/usage contract is rendered by fj itself (pkg/cmd/errors.go):
	// status first, body once, no usage block on a runtime error. os.Exit keeps
	// the code; nothing here may print the error a second time.
	os.Exit(fj.ExecuteRoot(fj.NewRootCmd()))
}
