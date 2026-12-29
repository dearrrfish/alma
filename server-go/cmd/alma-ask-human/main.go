// Command alma-ask-human serves the ask_human MCP tool over stdin and stdout.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/yetone/alma/server-go/internal/decisionmcp"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := decisionmcp.Run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "alma-ask-human: MCP connection failed")
		os.Exit(1)
	}
}
