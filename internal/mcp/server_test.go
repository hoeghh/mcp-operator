package mcp

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	k8s "github.com/bura-io/bura-mcp/internal/k8s"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/bura-io/bura-mcp/internal/config"
	"github.com/bura-io/bura-mcp/internal/crd"
	"github.com/bura-io/bura-mcp/internal/executor"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

const (
	testWatchNamespace       = "agents"
	testExecutionNamespace   = "exec"
	testWorkspaceClaimHeader = "X-Bura-Workspace-Claim"
)

func testConfig(fallbackClaim string) *config.Config {
	return &config.Config{
		Transport:              config.TransportHTTP,
		ListenAddr:             ":0",
		EndpointPath:           "/mcp",
		WatchNamespace:         testWatchNamespace,
		ExecutionNamespace:     testExecutionNamespace,
		WorkspaceClaimHeader:   testWorkspaceClaimHeader,
		FallbackWorkspaceClaim: fallbackClaim,
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func helmLintTaskCR(name string) *crd.BuraRunTask {
	required := true
	return &crd.BuraRunTask{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testWatchNamespace},
		Spec: crd.BuraRunTaskSpec{
			ToolName:    "helm_lint",
			Description: "Lint a Helm chart in the agent workspace",
			Parameters: []crd.Parameter{
				{Name: "chart_path", Type: crd.ParameterTypeString, Description: "chart path", Required: &required, EnvVar: "CHART_PATH"},
			},
			Runner: crd.Runner{Image: "alpine/helm:3.16.1"},
		},
	}
}

func succeededTaskPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "task-pod-1",
			Namespace: testExecutionNamespace,
			Labels: map[string]string{
				executor.LabelTask:      "helm-lint",
				executor.LabelManagedBy: executor.ManagedByValue,
			},
		},
		Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
	}
}

func workspacePVC(name string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testExecutionNamespace},
	}
}

// newTestServer wires a Server against fake Kubernetes clients.
func newTestServer(t *testing.T, ctx context.Context, fallbackClaim string, seedObjs ...runtime.Object) (*Server, *k8s.Registry, *dynamicfake.FakeDynamicClient, *k8sfake.Clientset) {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := crd.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	dyn := dynamicfake.NewSimpleDynamicClient(scheme, seedObjs...)
	kube := k8sfake.NewSimpleClientset()

	registry := k8s.NewRegistry(dyn, testWatchNamespace, testLogger())
	exec := executor.New(kube, testExecutionNamespace, testLogger())
	srv := New(testConfig(fallbackClaim), registry, exec, testLogger())

	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server start: %v", err)
	}
	return srv, registry, dyn, kube
}

func newTestClient(t *testing.T, ctx context.Context, srv *Server) *client.Client {
	t.Helper()
	c, err := client.NewInProcessClient(srv.MCPServer())
	if err != nil {
		t.Fatalf("new in-process client: %v", err)
	}
	if err := c.Start(ctx); err != nil {
		t.Fatalf("client start: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.Initialize(ctx, mcp.InitializeRequest{
		Params: mcp.InitializeParams{
			ClientInfo: mcp.Implementation{Name: "bura-mcp-test", Version: "v0.0.1"},
		},
	}); err != nil {
		t.Fatalf("client initialize: %v", err)
	}
	return c
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	var texts []string
	for _, content := range res.Content {
		if tc, ok := content.(mcp.TextContent); ok {
			texts = append(texts, tc.Text)
		}
	}
	if len(texts) == 0 {
		t.Fatalf("result has no text content: %+v", res.Content)
	}
	return strings.Join(texts, "\n")
}

func TestServerEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	task := helmLintTaskCR("helm-lint")
	srv, _, _, kube := newTestServer(t, ctx, "workspace-agent-1", task)
	// Seed the pod and PVC the executor expects in the execution namespace.
	if _, err := kube.CoreV1().Pods(testExecutionNamespace).Create(ctx, succeededTaskPod(), metav1.CreateOptions{}); err != nil {
		t.Fatalf("seed pod: %v", err)
	}
	if _, err := kube.CoreV1().PersistentVolumeClaims(testExecutionNamespace).Create(ctx, workspacePVC("workspace-agent-1"), metav1.CreateOptions{}); err != nil {
		t.Fatalf("seed pvc: %v", err)
	}

	c := newTestClient(t, ctx, srv)

	// tools/list exposes the task as a tool with the rendered schema.
	listRes, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(listRes.Tools) != 1 {
		t.Fatalf("tools = %d, want 1", len(listRes.Tools))
	}
	tool := listRes.Tools[0]
	if tool.Name != "helm_lint" {
		t.Errorf("tool name = %q, want helm_lint", tool.Name)
	}
	if tool.Description != "Lint a Helm chart in the agent workspace" {
		t.Errorf("tool description = %q", tool.Description)
	}
	if tool.InputSchema.Type != "object" {
		t.Errorf("input schema type = %q, want object", tool.InputSchema.Type)
	}
	if _, ok := tool.InputSchema.Properties["chart_path"]; !ok {
		t.Errorf("input schema properties = %v, want chart_path", tool.InputSchema.Properties)
	}
	if len(tool.InputSchema.Required) != 1 || tool.InputSchema.Required[0] != "chart_path" {
		t.Errorf("input schema required = %v, want [chart_path]", tool.InputSchema.Required)
	}
	if tool.InputSchema.AdditionalProperties != false {
		t.Errorf("additionalProperties = %v, want false", tool.InputSchema.AdditionalProperties)
	}

	// tools/call runs the task and returns the task-runner logs.
	callRes, err := c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "helm_lint",
			Arguments: map[string]any{"chart_path": "/workspace/chart"},
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if callRes.IsError {
		t.Errorf("IsError = true, want false; text = %q", resultText(t, callRes))
	}
	if got := resultText(t, callRes); got != "fake logs" {
		t.Errorf("result text = %q, want the fake log body", got)
	}

	// Missing required argument is reported as a tool error, not a protocol error.
	callRes, err = c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "helm_lint", Arguments: map[string]any{}},
	})
	if err != nil {
		t.Fatalf("CallTool(missing arg): %v", err)
	}
	if !callRes.IsError {
		t.Error("IsError = false for missing required argument")
	}
	if got := resultText(t, callRes); !strings.Contains(got, "missing required argument") {
		t.Errorf("result text = %q, want missing-required message", got)
	}

	// Unknown argument is rejected.
	callRes, err = c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "helm_lint",
			Arguments: map[string]any{"chart_path": "x", "evil": "y"},
		},
	})
	if err != nil {
		t.Fatalf("CallTool(unknown arg): %v", err)
	}
	if !callRes.IsError || !strings.Contains(resultText(t, callRes), "unknown argument") {
		t.Errorf("result = (isError=%v, %q), want unknown-argument error", callRes.IsError, resultText(t, callRes))
	}

	// Wrong argument type is rejected.
	callRes, err = c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "helm_lint",
			Arguments: map[string]any{"chart_path": 42},
		},
	})
	if err != nil {
		t.Fatalf("CallTool(bad type): %v", err)
	}
	if !callRes.IsError || !strings.Contains(resultText(t, callRes), "expected a string") {
		t.Errorf("result = (isError=%v, %q), want type error", callRes.IsError, resultText(t, callRes))
	}
}

func TestServerWorkspaceClaimResolution(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	task := helmLintTaskCR("helm-lint")
	// No fallback claim configured: requests must carry the header.
	srv, _, _, kube := newTestServer(t, ctx, "", task)
	if _, err := kube.CoreV1().Pods(testExecutionNamespace).Create(ctx, succeededTaskPod(), metav1.CreateOptions{}); err != nil {
		t.Fatalf("seed pod: %v", err)
	}
	if _, err := kube.CoreV1().PersistentVolumeClaims(testExecutionNamespace).Create(ctx, workspacePVC("workspace-agent-1"), metav1.CreateOptions{}); err != nil {
		t.Fatalf("seed pvc: %v", err)
	}
	c := newTestClient(t, ctx, srv)

	// Without the header the call fails with guidance.
	callRes, err := c.CallTool(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "helm_lint",
			Arguments: map[string]any{"chart_path": "x"},
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !callRes.IsError {
		t.Error("IsError = false without a workspace claim")
	}
	if got := resultText(t, callRes); !strings.Contains(got, testWorkspaceClaimHeader) {
		t.Errorf("result text = %q, want it to mention the claim header", got)
	}

	// With the header the call succeeds. Note the in-process transport does
	// not populate request headers, so drive the handler directly here.
	req := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "helm_lint",
			Arguments: map[string]any{"chart_path": "x"},
		},
	}
	req.Header = http.Header{testWorkspaceClaimHeader: []string{"workspace-agent-1"}}
	callRes, err = srv.handleCallTool(ctx, "helm-lint", req)
	if err != nil {
		t.Fatalf("handleCallTool: %v", err)
	}
	if callRes.IsError {
		t.Errorf("IsError = true, want false; text = %q", resultText(t, callRes))
	}

	// An invalid claim name in the header is rejected.
	req = mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "helm_lint",
			Arguments: map[string]any{"chart_path": "x"},
		},
	}
	req.Header = http.Header{testWorkspaceClaimHeader: []string{"BAD_NAME"}}
	callRes, err = srv.handleCallTool(ctx, "helm-lint", req)
	if err != nil {
		t.Fatalf("handleCallTool: %v", err)
	}
	if !callRes.IsError || !strings.Contains(resultText(t, callRes), "DNS-1123") {
		t.Errorf("result = (isError=%v, %q), want DNS-1123 error", callRes.IsError, resultText(t, callRes))
	}
}

func TestToolsListChangedNotification(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, registry, dyn, _ := newTestServer(t, ctx, "", helmLintTaskCR("helm-lint"))
	c := newTestClient(t, ctx, srv)

	notifications := make(chan mcp.JSONRPCNotification, 32)
	c.OnNotification(func(n mcp.JSONRPCNotification) { notifications <- n })

	// Wait until the watch is established so the create is not missed.
	select {
	case <-registry.Ready():
	case <-time.After(10 * time.Second):
		t.Fatal("registry never became ready")
	}

	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(helmLintTaskCR("trivy-scan"))
	if err != nil {
		t.Fatalf("ToUnstructured: %v", err)
	}
	obj["apiVersion"] = crd.SchemeGroupVersion.String()
	obj["kind"] = crd.Kind
	obj["metadata"].(map[string]any)["namespace"] = testWatchNamespace
	obj["spec"].(map[string]any)["toolName"] = "trivy_scan"
	if _, err := dyn.Resource(crd.BuraRunTaskResource).Namespace(testWatchNamespace).
		Create(ctx, &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create task: %v", err)
	}

	if !waitForNotification(t, notifications, mcp.MethodNotificationToolsListChanged, 10*time.Second) {
		t.Fatal("no tools/list_changed notification after task creation")
	}

	listRes, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(listRes.Tools) != 2 {
		t.Errorf("tools = %d, want 2", len(listRes.Tools))
	}

	// Delete the new task; another notification must follow.
	if err := dyn.Resource(crd.BuraRunTaskResource).Namespace(testWatchNamespace).
		Delete(ctx, "trivy-scan", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete task: %v", err)
	}
	if !waitForNotification(t, notifications, mcp.MethodNotificationToolsListChanged, 10*time.Second) {
		t.Fatal("no tools/list_changed notification after task deletion")
	}
	listRes, err = c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(listRes.Tools) != 1 {
		t.Errorf("tools = %d, want 1 after deletion", len(listRes.Tools))
	}
}

func waitForNotification(t *testing.T, ch chan mcp.JSONRPCNotification, method string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case n := <-ch:
			if n.Method == method {
				return true
			}
			// Other notifications (e.g. progress) are ignored but must not
			// block the wait.
		case <-deadline:
			return false
		}
	}
}

func TestProgressNotifications(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, _, _, kube := newTestServer(t, ctx, "workspace-agent-1", helmLintTaskCR("helm-lint"))

	// Seed a pod that starts Pending so the executor reports transitions.
	pod := succeededTaskPod()
	pod.Status.Phase = corev1.PodPending
	if _, err := kube.CoreV1().Pods(testExecutionNamespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("seed pod: %v", err)
	}
	if _, err := kube.CoreV1().PersistentVolumeClaims(testExecutionNamespace).Create(ctx, workspacePVC("workspace-agent-1"), metav1.CreateOptions{}); err != nil {
		t.Fatalf("seed pvc: %v", err)
	}

	c := newTestClient(t, ctx, srv)
	notifications := make(chan mcp.JSONRPCNotification, 64)
	c.OnNotification(func(n mcp.JSONRPCNotification) { notifications <- n })

	callDone := make(chan *mcp.CallToolResult, 1)
	go func() {
		res, err := c.CallTool(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "helm_lint",
				Arguments: map[string]any{"chart_path": "x"},
				Meta:      &mcp.Meta{ProgressToken: "tok-1"},
			},
		})
		if err != nil {
			t.Errorf("CallTool: %v", err)
		}
		callDone <- res
	}()

	// Drive the pod Pending -> Running -> Succeeded while the call is in
	// flight. The executor's pod watch must observe both transitions.
	time.Sleep(300 * time.Millisecond)
	updated := pod.DeepCopy()
	updated.Status.Phase = corev1.PodRunning
	if _, err := kube.CoreV1().Pods(testExecutionNamespace).Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update pod: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	final := updated.DeepCopy()
	final.Status.Phase = corev1.PodSucceeded
	if _, err := kube.CoreV1().Pods(testExecutionNamespace).Update(ctx, final, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update pod: %v", err)
	}

	select {
	case res := <-callDone:
		if res != nil && res.IsError {
			t.Errorf("IsError = true, want false; text = %q", resultText(t, res))
		}
	case <-time.After(30 * time.Second):
		t.Fatal("CallTool did not finish")
	}

	// Collect progress notifications for the token.
	var progressMessages []string
	deadline := time.After(5 * time.Second)
collect:
	for {
		select {
		case n := <-notifications:
			if n.Method == string(mcp.MethodNotificationProgress) {
				fields := n.Params.AdditionalFields
				if fields["progressToken"] != "tok-1" {
					t.Errorf("progress token = %v, want tok-1", fields["progressToken"])
				}
				if msg, ok := fields["message"].(string); ok {
					progressMessages = append(progressMessages, msg)
				}
			}
		case <-deadline:
			break collect
		}
	}
	joined := strings.Join(progressMessages, "\n")
	if !strings.Contains(joined, "Pending") {
		t.Errorf("progress messages missing Pending: %q", joined)
	}
	if !strings.Contains(joined, "Running") {
		t.Errorf("progress messages missing Running: %q", joined)
	}
}

func TestValidateArguments(t *testing.T) {
	required := true
	spec := &crd.BuraRunTaskSpec{
		Parameters: []crd.Parameter{
			{Name: "chart_path", Type: crd.ParameterTypeString, Description: "d", Required: &required, EnvVar: "CHART_PATH"},
			{Name: "strict", Type: crd.ParameterTypeBoolean, Description: "d", EnvVar: "STRICT"},
			{Name: "retries", Type: crd.ParameterTypeInteger, Description: "d", EnvVar: "RETRIES"},
		},
	}

	t.Run("valid arguments pass through", func(t *testing.T) {
		out, err := ValidateArguments(spec, map[string]any{
			"chart_path": "x",
			"strict":     true,
			"retries":    float64(3),
		})
		if err != nil {
			t.Fatalf("ValidateArguments: %v", err)
		}
		if len(out) != 3 {
			t.Errorf("out = %v, want 3 entries", out)
		}
	})

	t.Run("missing required", func(t *testing.T) {
		_, err := ValidateArguments(spec, map[string]any{"strict": true})
		if err == nil || !strings.Contains(err.Error(), `missing required argument "chart_path"`) {
			t.Errorf("err = %v, want missing required", err)
		}
	})

	t.Run("unknown argument", func(t *testing.T) {
		_, err := ValidateArguments(spec, map[string]any{"chart_path": "x", "nope": 1})
		if err == nil || !strings.Contains(err.Error(), "unknown argument") {
			t.Errorf("err = %v, want unknown argument", err)
		}
	})

	t.Run("type mismatches", func(t *testing.T) {
		cases := []map[string]any{
			{"chart_path": 1},
			{"chart_path": "x", "strict": "yes"},
			{"chart_path": "x", "retries": 1.5},
			{"chart_path": "x", "retries": "3"},
		}
		for _, args := range cases {
			if _, err := ValidateArguments(spec, args); err == nil {
				t.Errorf("ValidateArguments(%v) = nil error, want error", args)
			}
		}
	})

	t.Run("optional omitted", func(t *testing.T) {
		out, err := ValidateArguments(spec, map[string]any{"chart_path": "x"})
		if err != nil {
			t.Fatalf("ValidateArguments: %v", err)
		}
		if len(out) != 1 {
			t.Errorf("out = %v, want only chart_path", out)
		}
	})

	t.Run("no parameters", func(t *testing.T) {
		out, err := ValidateArguments(&crd.BuraRunTaskSpec{}, map[string]any{})
		if err != nil || len(out) != 0 {
			t.Errorf("ValidateArguments(empty) = (%v, %v)", out, err)
		}
		_, err = ValidateArguments(&crd.BuraRunTaskSpec{}, map[string]any{"x": 1})
		if err == nil {
			t.Error("unknown argument with no declared parameters accepted")
		}
	})
}

func TestBuildToolInvalidSpecSkipped(t *testing.T) {
	ctx := context.Background()
	srv, _, _, _ := newTestServer(t, ctx, "", helmLintTaskCR("helm-lint"))

	// A task with an invalid spec must not produce a tool.
	bad := helmLintTaskCR("bad")
	bad.Spec.ToolName = "helm.lint" // dots are invalid
	if _, err := srv.buildTool(bad); err == nil {
		t.Error("buildTool accepted an invalid spec")
	}

	// refreshTools must survive the bad task and keep the good one.
	srv.refreshTools()
	if len(srv.MCPServer().ListTools()) != 1 {
		t.Errorf("tools = %d, want 1", len(srv.MCPServer().ListTools()))
	}
}

func TestBuildToolDuplicateToolNames(t *testing.T) {
	ctx := context.Background()
	first := helmLintTaskCR("first")
	second := helmLintTaskCR("second") // same spec.toolName: helm_lint
	srv, _, _, _ := newTestServer(t, ctx, "", first, second)

	// Exactly one tool may claim the name; the duplicate is skipped with a
	// logged error rather than crashing SetTools.
	tools := srv.MCPServer().ListTools()
	if len(tools) != 1 {
		t.Errorf("tools = %d, want 1 (duplicate tool names must collapse)", len(tools))
	}
}
