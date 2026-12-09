package k8s

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/bura-io/bura-mcp/internal/crd"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := crd.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	return scheme
}

func newTask(name, toolName string) *crd.BuraRunTask {
	return &crd.BuraRunTask{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "agents"},
		Spec: crd.BuraRunTaskSpec{
			ToolName:    toolName,
			Description: "task " + name,
			Runner:      crd.Runner{Image: "alpine/helm:3.16.1"},
		},
	}
}

func toUnstructured(t *testing.T, task *crd.BuraRunTask) *unstructured.Unstructured {
	t.Helper()
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(task)
	if err != nil {
		t.Fatalf("ToUnstructured: %v", err)
	}
	obj["apiVersion"] = crd.SchemeGroupVersion.String()
	obj["kind"] = crd.Kind
	return &unstructured.Unstructured{Object: obj}
}

func TestSyncListsAndSorts(t *testing.T) {
	ctx := context.Background()
	scheme := testScheme(t)
	dyn := dynamicfake.NewSimpleDynamicClient(scheme,
		newTask("zeta-lint", "zeta_lint"),
		newTask("alpha-lint", "alpha_lint"),
	)

	reg := NewRegistry(dyn, "agents", testLogger())
	if err := reg.Sync(ctx); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	tasks := reg.Tasks()
	if len(tasks) != 2 {
		t.Fatalf("Tasks() returned %d tasks, want 2", len(tasks))
	}
	if tasks[0].Name != "alpha-lint" || tasks[1].Name != "zeta-lint" {
		t.Errorf("Tasks() not sorted by name: %q, %q", tasks[0].Name, tasks[1].Name)
	}

	task, ok := reg.Get("alpha-lint")
	if !ok {
		t.Fatal("Get(alpha-lint) = false, want true")
	}
	// Defaults must survive the unstructured round trip.
	if task.Spec.GetTimeoutSeconds() != crd.DefaultTimeoutSeconds {
		t.Errorf("GetTimeoutSeconds() = %d, want default %d",
			task.Spec.GetTimeoutSeconds(), crd.DefaultTimeoutSeconds)
	}
	if !task.Spec.Workspace.IsEnabled() {
		t.Error("nil workspace should default to enabled after round trip")
	}
	if task.Spec.ToolName != "alpha_lint" {
		t.Errorf("ToolName = %q, want alpha_lint", task.Spec.ToolName)
	}

	if _, ok := reg.Get("missing"); ok {
		t.Error("Get(missing) = true, want false")
	}
}

func TestSyncSkipsUnconvertibleObjects(t *testing.T) {
	ctx := context.Background()
	scheme := testScheme(t)
	dyn := dynamicfake.NewSimpleDynamicClient(scheme, newTask("good", "good_tool"))

	// Seed an object whose spec cannot be converted into the typed Go struct.
	bad := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": crd.SchemeGroupVersion.String(),
		"kind":       crd.Kind,
		"metadata":   map[string]any{"name": "bad", "namespace": "agents"},
		"spec": map[string]any{
			"toolName":       "bad_tool",
			"description":    "bad",
			"timeoutSeconds": "not-an-integer",
			"runner":         map[string]any{"image": "alpine"},
		},
	}}
	if _, err := dyn.Resource(crd.BuraRunTaskResource).Namespace("agents").
		Create(ctx, bad, metav1.CreateOptions{}); err != nil {
		t.Fatalf("seed bad object: %v", err)
	}

	reg := NewRegistry(dyn, "agents", testLogger())
	if err := reg.Sync(ctx); err != nil {
		t.Fatalf("Sync with unconvertible object: %v", err)
	}
	tasks := reg.Tasks()
	if len(tasks) != 1 || tasks[0].Name != "good" {
		t.Errorf("Tasks() = %+v, want only the convertible object", tasks)
	}
}

func TestWatchEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	scheme := testScheme(t)
	dyn := dynamicfake.NewSimpleDynamicClient(scheme)
	reg := NewRegistry(dyn, "agents", testLogger())

	events := make(chan TaskEvent, 16)
	runErr := make(chan error, 1)
	go func() {
		runErr <- reg.Run(ctx, func(ev TaskEvent) { events <- ev })
	}()

	select {
	case <-reg.Ready():
	case <-time.After(10 * time.Second):
		t.Fatal("registry never became ready")
	}

	client := dyn.Resource(crd.BuraRunTaskResource).Namespace("agents")

	// Create.
	task := newTask("helm-lint", "helm_lint")
	if _, err := client.Create(ctx, toUnstructured(t, task), metav1.CreateOptions{}); err != nil {
		t.Fatalf("create: %v", err)
	}
	select {
	case ev := <-events:
		if ev.Type != TaskAdded {
			t.Errorf("create event type = %v, want %v", ev.Type, TaskAdded)
		}
		if ev.Task.Name != "helm-lint" || ev.Task.Spec.ToolName != "helm_lint" {
			t.Errorf("create event task = %+v, want helm-lint/helm_lint", ev.Task)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Added event")
	}
	if _, ok := reg.Get("helm-lint"); !ok {
		t.Error("snapshot does not contain the created task")
	}

	// Update.
	created, err := client.Get(ctx, "helm-lint", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	created.Object["spec"].(map[string]any)["description"] = "updated description"
	if _, err := client.Update(ctx, created, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update: %v", err)
	}
	select {
	case ev := <-events:
		if ev.Type != TaskModified {
			t.Errorf("update event type = %v, want %v", ev.Type, TaskModified)
		}
		if ev.Task.Spec.Description != "updated description" {
			t.Errorf("update event task description = %q, want %q",
				ev.Task.Spec.Description, "updated description")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Modified event")
	}

	// Delete.
	if err := client.Delete(ctx, "helm-lint", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	select {
	case ev := <-events:
		if ev.Type != TaskDeleted {
			t.Errorf("delete event type = %v, want %v", ev.Type, TaskDeleted)
		}
		if ev.Task.Name != "helm-lint" {
			t.Errorf("delete event task = %q, want helm-lint", ev.Task.Name)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Deleted event")
	}
	if _, ok := reg.Get("helm-lint"); ok {
		t.Error("snapshot still contains the deleted task")
	}

	// Cancelling the context must stop Run.
	cancel()
	select {
	case err := <-runErr:
		if err == nil {
			t.Error("Run after cancel = nil, want context error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop after context cancellation")
	}
}

func TestTaskEventTypeString(t *testing.T) {
	if TaskAdded.String() != "Added" || TaskModified.String() != "Modified" || TaskDeleted.String() != "Deleted" {
		t.Errorf("unexpected TaskEventType strings: %q %q %q",
			TaskAdded, TaskModified, TaskDeleted)
	}
}
