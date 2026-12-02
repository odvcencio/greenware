package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"m31labs.dev/greenware/mcp"
)

const mcpUsage = "  greenware mcp\n"

func runMCP(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintf(stderr, "greenware mcp: unexpected arguments %v\nusage:\n%s", args, mcpUsage)
		return 2
	}
	srv := mcp.NewServer("0.2.0")
	if err := srv.Serve(ctx, os.Stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "greenware mcp: %v\n", err)
		return 1
	}
	return 0
}
