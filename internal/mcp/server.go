package mcp

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/bura-io/bura-mcp/internal/config"
	"github.com/bura-io/bura-mcp/internal/crd"
	"github.com/bura-io/bura-mcp/internal/executor"
	"github.com/bura-io/bura-mcp/internal/k8s"
)

const (
	// ServerName is the MCP implementation name advertised to clients.
	ServerName = "bura-mcp"
	// ServerVersion is the MCP implementation version advertised to clients.
	ServerVersion = "1.0.0"

	// serverInstructions is returned in the initialize result to orient
	// agents using this server.
	serverInstructions = "This server exposes Kubernetes-backed tools defined by BuraRunTask custom resources. " +
		"Tasks that enable a workspace run with the caller's RWX PersistentVolumeClaim mounted read-only at the task's mountPath (default /workspace). " +
		"Identify your workspace by sending the " + config.DefaultWorkspaceClaimHeader + " request header with your PVC name (e.g. workspace-agent-<id>). " +
		"Tool output is tail-truncated to the task's maxOutputBytes; long-running tasks emit progress notifications when the request carries a progress token."
)

// Server adapts a BuraRunTask registry and Job executor to the MCP protocol.
type Server struct {
	cfg      *config.Config
	registry *k8s.Registry
	executor *executor.Executor
	log      *slog.Logger
	mcp      *mcpserver.MCPServer
}

// New returns an MCP Server backed by the given registry and executor.
func New(cfg *config.Config, registry *k8s.Registry, exec *executor.Executor, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{cfg: cfg, registry: registry, executor: exec, log: log}
	s.mcp = mcpserver.NewMCPServer(
		ServerName,
		ServerVersion,
		mcpserver.WithToolCapabilities(true),
		mcpserver.WithInstructions(serverInstructions),
	)
	return s
}

// MCPServer exposes the underlying SDK server instance, used to start
// transports and by tests.
func (s *Server) MCPServer() *mcpserver.MCPServer {
	return s.mcp
}

// Start performs the initial task list, registers the tools and begins
// following task changes. Every BuraRunTask add/change/delete triggers a
// tools/list rebuild; the SDK emits notifications/tools/list_changed to
// connected sessions.
func (s *Server) Start(ctx context.Context) error {
	if err := s.registry.Sync(ctx); err != nil {
		return fmt.Errorf("sync task registry: %w", err)
	}
	s.refreshTools()
	go s.followTasks(ctx)
	return nil
}

// followTasks keeps the tool list in sync with the BuraRunTask watch until
// ctx is cancelled.
func (s *Server) followTasks(ctx context.Context) {
	err := s.registry.Run(ctx, func(ev k8s.TaskEvent) {
		s.log.Info("BuraRunTask changed; refreshing tools",
			"event", ev.Type.String(), "task", ev.Task.Name)
		s.refreshTools()
	})
	if err != nil && ctx.Err() == nil {
		s.log.Error("BuraRunTask registry watch terminated", "error", err)
	}
}

// refreshTools rebuilds the MCP tool list from the current registry snapshot.
func (s *Server) refreshTools() {
	tasks := s.registry.Tasks()
	tools := make([]mcpserver.ServerTool, 0, len(tasks))
	seenToolNames := make(map[string]string, len(tasks))
	for _, task := range tasks {
		tool, err := s.buildTool(task)
		if err != nil {
			s.log.Error("skipping BuraRunTask", "task", task.Name, "error", err)
			continue
		}
		if owner, dup := seenToolNames[tool.Tool.Name]; dup {
			s.log.Error("duplicate MCP tool name; keeping the first task",
				"tool", tool.Tool.Name, "task", task.Name, "already_registered_by", owner)
			continue
		}
		seenToolNames[tool.Tool.Name] = task.Name
		tools = append(tools, tool)
	}
	s.mcp.SetTools(tools...)
	s.log.Info("registered MCP tools", "count", len(tools))
}

// buildTool renders one BuraRunTask as an MCP tool plus its call handler.
func (s *Server) buildTool(task *crd.BuraRunTask) (mcpserver.ServerTool, error) {
	if err := task.Spec.Validate(); err != nil {
		return mcpserver.ServerTool{}, fmt.Errorf("invalid spec: %w", err)
	}
	schema, err := BuildInputSchema(task.Spec.Parameters)
	if err != nil {
		return mcpserver.ServerTool{}, fmt.Errorf("build input schema: %w", err)
	}

	tool := mcp.NewToolWithRawSchema(task.Spec.ToolName, task.Spec.Description, schema)
	tool.Annotations = mcp.ToolAnnotation{
		ReadOnlyHint:    mcp.ToBoolPtr(false),
		DestructiveHint: mcp.ToBoolPtr(false),
		IdempotentHint:  mcp.ToBoolPtr(false),
		OpenWorldHint:   mcp.ToBoolPtr(true),
	}

	// The handler resolves the task by name at call time so that the newest
	// spec always wins, even while a watch event is in flight.
	taskName := task.Name
	handler := func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.handleCallTool(ctx, taskName, req)
	}
	return mcpserver.ServerTool{Tool: tool, Handler: handler}, nil
}

// handleCallTool validates a tools/call request and runs the task.
func (s *Server) handleCallTool(
	ctx context.Context,
	taskName string,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	task, ok := s.registry.Get(taskName)
	if !ok {
		return mcp.NewToolResultError(
			fmt.Sprintf("BuraRunTask %q is no longer available", taskName)), nil
	}

	arguments, err := ValidateArguments(&task.Spec, req.GetArguments())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	claim := ""
	if task.Spec.Workspace.IsEnabled() {
		claim, err = s.resolveWorkspaceClaim(req)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
	}

	var step int
	progress := func(message string) {
		step++
		token := progressToken(req)
		if token == nil {
			return
		}
		msg := message
		if err := s.mcp.SendProgressNotificationToClient(ctx,
			mcp.NewProgressNotification(token, float64(step), nil, &msg)); err != nil {
			s.log.Debug("send progress notification", "error", err)
		}
	}

	result, err := s.executor.Run(ctx, task, arguments, claim, progress)
	if err != nil {
		s.log.Error("task execution failed", "task", taskName, "error", err)
		return mcp.NewToolResultError(fmt.Sprintf("task execution failed: %v", err)), nil
	}

	out := mcp.NewToolResultText(result.Output)
	out.IsError = result.IsError
	return out, nil
}

func progressToken(req mcp.CallToolRequest) mcp.ProgressToken {
	if req.Params.Meta == nil {
		return nil
	}
	return req.Params.Meta.ProgressToken
}

// ValidateArguments checks the caller's arguments against the task's
// parameter schema: unknown keys are rejected and every provided value must
// match its declared type. Missing required arguments are reported; optional
// arguments are left for the executor to fill from CRD defaults.
func ValidateArguments(spec *crd.BuraRunTaskSpec, arguments map[string]any) (map[string]any, error) {
	declared := make(map[string]crd.Parameter, len(spec.Parameters))
	for _, p := range spec.Parameters {
		declared[p.Name] = p
	}

	for key := range arguments {
		if _, ok := declared[key]; !ok {
			return nil, fmt.Errorf("unknown argument %q: the task accepts: %s",
				key, describeParameters(spec.Parameters))
		}
	}

	out := make(map[string]any, len(arguments))
	for _, p := range spec.Parameters {
		value, present := arguments[p.Name]
		if !present {
			if p.IsRequired() {
				return nil, fmt.Errorf("missing required argument %q", p.Name)
			}
			// Optional and omitted: the executor applies the CRD default or
			// skips the environment variable entirely.
			continue
		}
		if err := checkArgumentType(&p, value); err != nil {
			return nil, fmt.Errorf("argument %q: %w", p.Name, err)
		}
		out[p.Name] = value
	}
	return out, nil
}

func checkArgumentType(p *crd.Parameter, value any) error {
	switch p.Type {
	case crd.ParameterTypeString:
		if _, ok := value.(string); !ok {
			return fmt.Errorf("expected a string, got %T", value)
		}
	case crd.ParameterTypeInteger:
		switch n := value.(type) {
		case float64:
			if isNonIntegerFloat(n) {
				return fmt.Errorf("expected an integer, got %v", n)
			}
		case int, int32, int64:
		default:
			return fmt.Errorf("expected an integer, got %T", value)
		}
	case crd.ParameterTypeBoolean:
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("expected a boolean, got %T", value)
		}
	default:
		return fmt.Errorf("unsupported parameter type %q", p.Type)
	}
	return nil
}

func isNonIntegerFloat(f float64) bool {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return true
	}
	return f != math.Trunc(f)
}

func describeParameters(params []crd.Parameter) string {
	if len(params) == 0 {
		return "none"
	}
	names := make([]string, 0, len(params))
	for _, p := range params {
		names = append(names, p.Name)
	}
	return strings.Join(names, ", ")
}

// resolveWorkspaceClaim determines the caller's workspace PVC claim name from
// the request header, falling back to the configured local-testing claim.
func (s *Server) resolveWorkspaceClaim(req mcp.CallToolRequest) (string, error) {
	if s.cfg.WorkspaceClaimHeader != "" {
		if v := strings.TrimSpace(req.Header.Get(s.cfg.WorkspaceClaimHeader)); v != "" {
			if err := k8s.ValidateClaimName(v); err != nil {
				return "", fmt.Errorf("workspace claim from header %q: %w", s.cfg.WorkspaceClaimHeader, err)
			}
			return v, nil
		}
	}
	if s.cfg.FallbackWorkspaceClaim != "" {
		if err := k8s.ValidateClaimName(s.cfg.FallbackWorkspaceClaim); err != nil {
			return "", fmt.Errorf("configured fallback workspace claim: %w", err)
		}
		return s.cfg.FallbackWorkspaceClaim, nil
	}
	return "", fmt.Errorf(
		"this task mounts a workspace: set the %q request header to your PersistentVolumeClaim name (e.g. workspace-agent-<id>), or configure --fallback-workspace-claim for local testing",
		s.cfg.WorkspaceClaimHeader)
}
