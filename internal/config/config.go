// Package config resolves bura-mcp runtime configuration from CLI flags and
// environment variables. Flags take precedence over environment variables,
// which take precedence over built-in defaults.
package config

import (
	"flag"
	"fmt"
	"strings"

	"github.com/bura-io/bura-mcp/internal/k8s"
)

// Supported transports.
const (
	// TransportHTTP serves the MCP server over Streamable HTTP.
	TransportHTTP = "http"
	// TransportStdio serves the MCP server over stdin/stdout for local
	// testing.
	TransportStdio = "stdio"
)

// Environment variables read by Load.
const (
	// EnvWatchNamespace is the namespace whose BuraRunTask resources are
	// watched. Required.
	EnvWatchNamespace = "WATCH_NAMESPACE"
	// EnvExecutionNamespace is the namespace batch/v1 Jobs are created in.
	// Defaults to WATCH_NAMESPACE.
	EnvExecutionNamespace = "EXECUTION_NAMESPACE"
	// EnvFallbackWorkspaceClaim is a workspace PVC claim name used when a
	// request does not carry the workspace claim header. Intended for local
	// testing.
	EnvFallbackWorkspaceClaim = "BURA_FALLBACK_WORKSPACE_CLAIM"
	// EnvListenAddr is the TCP address the HTTP transport listens on.
	EnvListenAddr = "BURA_LISTEN_ADDR"
	// EnvEndpointPath is the Streamable HTTP endpoint path.
	EnvEndpointPath = "BURA_ENDPOINT_PATH"
	// EnvWorkspaceClaimHeader is the request header carrying the caller's
	// workspace PVC claim name.
	EnvWorkspaceClaimHeader = "BURA_WORKSPACE_CLAIM_HEADER"
	// EnvTransport selects the transport when --transport is not given.
	EnvTransport = "BURA_TRANSPORT"
)

// Built-in defaults.
const (
	// DefaultListenAddr is the default HTTP listen address.
	DefaultListenAddr = ":8080"
	// DefaultEndpointPath is the default Streamable HTTP endpoint path.
	DefaultEndpointPath = "/mcp"
	// DefaultWorkspaceClaimHeader is the default request header used to
	// resolve the caller's workspace PVC claim name.
	DefaultWorkspaceClaimHeader = "X-Bura-Workspace-Claim"
)

// Config is the validated runtime configuration.
type Config struct {
	// Transport is "http" or "stdio".
	Transport string
	// ListenAddr is the TCP address for the HTTP transport.
	ListenAddr string
	// EndpointPath is the Streamable HTTP endpoint path.
	EndpointPath string
	// WatchNamespace is the namespace whose BuraRunTask resources are
	// exposed as MCP tools.
	WatchNamespace string
	// ExecutionNamespace is the namespace batch/v1 Jobs are created in.
	ExecutionNamespace string
	// WorkspaceClaimHeader is the request header carrying the caller's
	// workspace PVC claim name.
	WorkspaceClaimHeader string
	// FallbackWorkspaceClaim is used when a request does not carry the
	// workspace claim header. May be empty.
	FallbackWorkspaceClaim string
}

// Load parses args (as if from os.Args[1:]) and the process environment
// (via getenv) into a validated Config.
func Load(args []string, getenv func(string) string) (*Config, error) {
	cfg := &Config{}
	fs := flag.NewFlagSet("bura-mcp", flag.ContinueOnError)
	fs.StringVar(&cfg.Transport, "transport", "",
		`MCP transport to serve: "http" (Streamable HTTP) or "stdio" (local testing). Defaults to "http".`)
	fs.StringVar(&cfg.ListenAddr, "listen-addr", "",
		`TCP address for the HTTP transport (e.g. ":8080"). Defaults to $BURA_LISTEN_ADDR or ":8080".`)
	fs.StringVar(&cfg.EndpointPath, "endpoint-path", "",
		`Streamable HTTP endpoint path. Defaults to $BURA_ENDPOINT_PATH or "/mcp".`)
	fs.StringVar(&cfg.WorkspaceClaimHeader, "workspace-claim-header", "",
		`Request header carrying the caller's workspace PVC claim name. Defaults to $BURA_WORKSPACE_CLAIM_HEADER or "X-Bura-Workspace-Claim".`)
	fs.StringVar(&cfg.FallbackWorkspaceClaim, "fallback-workspace-claim", "",
		`Workspace PVC claim name used when a request does not carry the workspace claim header. For local testing only. Defaults to $BURA_FALLBACK_WORKSPACE_CLAIM.`)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	cfg.Transport = firstNonEmpty(cfg.Transport, getenv(EnvTransport), TransportHTTP)
	cfg.ListenAddr = firstNonEmpty(cfg.ListenAddr, getenv(EnvListenAddr), DefaultListenAddr)
	cfg.EndpointPath = firstNonEmpty(cfg.EndpointPath, getenv(EnvEndpointPath), DefaultEndpointPath)
	cfg.WorkspaceClaimHeader = firstNonEmpty(cfg.WorkspaceClaimHeader, getenv(EnvWorkspaceClaimHeader), DefaultWorkspaceClaimHeader)
	cfg.FallbackWorkspaceClaim = strings.TrimSpace(firstNonEmpty(cfg.FallbackWorkspaceClaim, getenv(EnvFallbackWorkspaceClaim)))
	cfg.WatchNamespace = strings.TrimSpace(getenv(EnvWatchNamespace))
	cfg.ExecutionNamespace = strings.TrimSpace(getenv(EnvExecutionNamespace))
	if cfg.ExecutionNamespace == "" {
		cfg.ExecutionNamespace = cfg.WatchNamespace
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks the configuration for internal consistency.
func (c *Config) Validate() error {
	switch c.Transport {
	case TransportHTTP, TransportStdio:
	case "":
		return fmt.Errorf("transport must not be empty")
	default:
		return fmt.Errorf("invalid transport %q: must be %q or %q", c.Transport, TransportHTTP, TransportStdio)
	}
	if err := k8s.ValidateNamespaceName(c.WatchNamespace); err != nil {
		return fmt.Errorf("%s: %w", EnvWatchNamespace, err)
	}
	if err := k8s.ValidateNamespaceName(c.ExecutionNamespace); err != nil {
		return fmt.Errorf("%s: %w", EnvExecutionNamespace, err)
	}
	if c.FallbackWorkspaceClaim != "" {
		if err := k8s.ValidateClaimName(c.FallbackWorkspaceClaim); err != nil {
			return fmt.Errorf("fallback workspace claim: %w", err)
		}
	}
	if c.Transport == TransportHTTP {
		if c.ListenAddr == "" {
			return fmt.Errorf("listen address must not be empty")
		}
		if !strings.HasPrefix(c.EndpointPath, "/") {
			return fmt.Errorf("endpoint path %q must start with %q", c.EndpointPath, "/")
		}
	}
	if c.WorkspaceClaimHeader == "" {
		return fmt.Errorf("workspace claim header must not be empty")
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
