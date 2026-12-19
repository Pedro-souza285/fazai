package main

// Part A owns this file: the MCP stdio server Claude Code starts (`fazai mcp`).

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

func runMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("mcp takes no arguments")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c, err := ipc.Dial(ctx, "")
	if err != nil {
		return err
	}
	defer c.Close()
	mcp.ServerVersion = version
	// The daemon passes the per-session capability in FAZAI_MCP_SESSION; the
	// proxy adds it to daemon calls, never to anything the model sees.
	return mcp.Serve(ctx, os.Stdin, os.Stdout, mcp.NewIPCProxy(c, os.Getenv("FAZAI_MCP_SESSION")))
}
