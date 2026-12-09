package main

// fj-mcp — the fj command surface as a Model Context Protocol server. The
// surface is generated from the same descriptor as the CLI (issue #206);
// this binary is the transport shell: one host per process (flags/env/key
// store), stdio, optional read-only mode.

import (
	"flag"
	"fmt"
	"log"
	"os"

	mcp "forgejo.org/fj/pkg/mcp"
)

func main() {
	host := flag.String("host", "", "Forgejo base URL (default: FORGEJO_HOST)")
	token := flag.String("token", "", "API token (default: fj key store, then FORGEJO_TOKEN)")
	readOnly := flag.Bool("read-only", false, "hide mutating methods")
	version := flag.Bool("version", false, "print the server version and exit")
	flag.Parse()

	if *version {
		fmt.Println("fj-mcp " + mcp.Version())
		os.Exit(0)
	}

	cli, err := mcp.Connect(*host, *token)
	if err != nil {
		log.Fatalf("fj-mcp: %v", err)
	}
	h := &mcp.Handlers{Client: cli, ReadOnly: *readOnly}
	// stdio: logs must stay on stderr — the protocol owns stdout.
	log.SetOutput(os.Stderr)
	if err := mcp.RunStdio(h, mcp.Version()); err != nil {
		log.Fatalf("fj-mcp: %v", err)
	}
}
