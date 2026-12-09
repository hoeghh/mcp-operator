package config

import (
	"errors"
	"flag"
	"strings"
	"testing"
)

func envMap(pairs map[string]string) func(string) string {
	return func(key string) string { return pairs[key] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(nil, envMap(map[string]string{
		EnvWatchNamespace: "bura-agents",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Transport != TransportHTTP {
		t.Errorf("Transport = %q, want %q", cfg.Transport, TransportHTTP)
	}
	if cfg.ListenAddr != DefaultListenAddr {
		t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, DefaultListenAddr)
	}
	if cfg.EndpointPath != DefaultEndpointPath {
		t.Errorf("EndpointPath = %q, want %q", cfg.EndpointPath, DefaultEndpointPath)
	}
	if cfg.WorkspaceClaimHeader != DefaultWorkspaceClaimHeader {
		t.Errorf("WorkspaceClaimHeader = %q, want %q", cfg.WorkspaceClaimHeader, DefaultWorkspaceClaimHeader)
	}
	if cfg.WatchNamespace != "bura-agents" {
		t.Errorf("WatchNamespace = %q, want bura-agents", cfg.WatchNamespace)
	}
	if cfg.ExecutionNamespace != "bura-agents" {
		t.Errorf("ExecutionNamespace = %q, want it to default to WatchNamespace", cfg.ExecutionNamespace)
	}
	if cfg.FallbackWorkspaceClaim != "" {
		t.Errorf("FallbackWorkspaceClaim = %q, want empty", cfg.FallbackWorkspaceClaim)
	}
}

func TestLoadFlagsAndEnv(t *testing.T) {
	cfg, err := Load(
		[]string{
			"--transport=stdio",
			"--listen-addr=:9999",
			"--endpoint-path=/mcp",
			"--workspace-claim-header=X-Test-Claim",
			"--fallback-workspace-claim=workspace-agent-1",
		},
		envMap(map[string]string{
			EnvWatchNamespace:         "agents",
			EnvExecutionNamespace:     "exec",
			EnvFallbackWorkspaceClaim: "ignored-because-flag-wins",
			EnvTransport:              "http",
		}),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Transport != TransportStdio {
		t.Errorf("Transport = %q, want %q (flag must win over env)", cfg.Transport, TransportStdio)
	}
	if cfg.ListenAddr != ":9999" {
		t.Errorf("ListenAddr = %q, want :9999", cfg.ListenAddr)
	}
	if cfg.WorkspaceClaimHeader != "X-Test-Claim" {
		t.Errorf("WorkspaceClaimHeader = %q, want X-Test-Claim", cfg.WorkspaceClaimHeader)
	}
	if cfg.FallbackWorkspaceClaim != "workspace-agent-1" {
		t.Errorf("FallbackWorkspaceClaim = %q, want workspace-agent-1", cfg.FallbackWorkspaceClaim)
	}
	if cfg.ExecutionNamespace != "exec" {
		t.Errorf("ExecutionNamespace = %q, want exec", cfg.ExecutionNamespace)
	}
}

func TestLoadEnvFallbacks(t *testing.T) {
	cfg, err := Load(nil, envMap(map[string]string{
		EnvWatchNamespace:         "agents",
		EnvTransport:              TransportStdio,
		EnvListenAddr:             ":7070",
		EnvEndpointPath:           "/rpc",
		EnvWorkspaceClaimHeader:   "X-Env-Claim",
		EnvFallbackWorkspaceClaim: "workspace-agent-9",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Transport != TransportStdio || cfg.ListenAddr != ":7070" ||
		cfg.EndpointPath != "/rpc" || cfg.WorkspaceClaimHeader != "X-Env-Claim" ||
		cfg.FallbackWorkspaceClaim != "workspace-agent-9" {
		t.Errorf("env fallbacks not applied: %+v", cfg)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{
			name: "missing watch namespace",
			env:  map[string]string{},
			want: EnvWatchNamespace,
		},
		{
			name: "invalid transport",
			args: []string{"--transport=grpc"},
			env:  map[string]string{EnvWatchNamespace: "agents"},
			want: "invalid transport",
		},
		{
			name: "invalid fallback claim",
			args: []string{"--fallback-workspace-claim=Workspace_Agent"},
			env:  map[string]string{EnvWatchNamespace: "agents"},
			want: "fallback workspace claim",
		},
		{
			name: "endpoint path without leading slash",
			args: []string{"--endpoint-path=mcp"},
			env:  map[string]string{EnvWatchNamespace: "agents"},
			want: "must start with",
		},
		{
			name: "invalid execution namespace",
			env: map[string]string{
				EnvWatchNamespace:     "agents",
				EnvExecutionNamespace: "Not_A	Namespace",
			},
			want: EnvExecutionNamespace,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(tc.args, envMap(tc.env))
			if err == nil {
				t.Fatal("Load returned nil error, want error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestLoadHelp(t *testing.T) {
	_, err := Load([]string{"--help"}, envMap(map[string]string{}))
	if !errors.Is(err, flag.ErrHelp) {
		t.Errorf("Load(--help) = %v, want flag.ErrHelp", err)
	}
}
