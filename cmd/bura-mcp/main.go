// Command bura-mcp is a production-grade Model Context Protocol (MCP) server
// that dynamically exposes Kubernetes BuraRunTask custom resources as MCP
// tools. Each BuraRunTask in the watched namespace becomes one tool; invoking
// a tool spawns a batch/v1 Job that runs the task with the calling agent's
// workspace PVC mounted, streams progress, and returns the task's output.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/bura-io/bura-mcp/internal/config"
	"github.com/bura-io/bura-mcp/internal/executor"
	"github.com/bura-io/bura-mcp/internal/k8s"
	"github.com/bura-io/bura-mcp/internal/mcp"
)

func main() {
	if err := run(); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(os.Stderr, "bura-mcp: %v\n", err)
			os.Exit(1)
		}
	}
}

func run() error {
	cfg, err := config.Load(os.Args[1:], os.Getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	// All diagnostics go to stderr: with the stdio transport, stdout is
	// reserved for JSON-RPC.
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clients, err := k8s.NewClients()
	if err != nil {
		return fmt.Errorf("kubernetes clients: %w", err)
	}
	logger.Info("connected to kubernetes",
		"watch_namespace", cfg.WatchNamespace,
		"execution_namespace", cfg.ExecutionNamespace,
		"transport", cfg.Transport)

	registry := k8s.NewRegistry(clients.Dynamic, cfg.WatchNamespace, logger)
	exec := executor.New(clients.Kube, cfg.ExecutionNamespace, logger)
	server := mcp.New(cfg, registry, exec, logger)

	if err := server.Start(ctx); err != nil {
		return err
	}

	switch cfg.Transport {
	case config.TransportHTTP:
		return server.RunHTTP(ctx)
	case config.TransportStdio:
		return server.RunStdio(ctx)
	default:
		// Unreachable: config.Load validates the transport.
		return fmt.Errorf("unknown transport %q", cfg.Transport)
	}
}
