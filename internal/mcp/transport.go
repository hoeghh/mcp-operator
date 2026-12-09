package mcp

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"time"

	mcpserver "github.com/mark3labs/mcp-go/server"
)

// shutdownTimeout bounds the graceful shutdown of the HTTP transport.
const shutdownTimeout = 10 * time.Second

// RunHTTP starts the Streamable HTTP transport and blocks until ctx is
// cancelled, at which point the server shuts down gracefully (active sessions
// are closed).
func (s *Server) RunHTTP(ctx context.Context) error {
	httpSrv := mcpserver.NewStreamableHTTPServer(s.mcp,
		mcpserver.WithEndpointPath(s.cfg.EndpointPath))

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpSrv.Start(s.cfg.ListenAddr)
	}()
	s.log.Info("serving MCP over streamable HTTP",
		"addr", s.cfg.ListenAddr, "endpoint", s.cfg.EndpointPath)

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		s.log.Info("shutting down streamable HTTP server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil &&
			!errors.Is(err, context.DeadlineExceeded) &&
			!errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

// RunStdio starts the stdio transport (JSON-RPC on stdin/stdout, diagnostics
// on stderr) and blocks until the session ends or ctx is cancelled. It is
// intended for local testing with MCP clients that speak stdio.
func (s *Server) RunStdio(ctx context.Context) error {
	stdioSrv := mcpserver.NewStdioServer(s.mcp)
	stdioSrv.SetErrorLogger(log.New(os.Stderr, "", 0))
	s.log.Info("serving MCP over stdio")
	err := stdioSrv.Listen(ctx, os.Stdin, os.Stdout)
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
