package executor

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func execTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func succeededPod(name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "exec",
			Labels: map[string]string{
				LabelTask:      "helm-lint",
				LabelManagedBy: ManagedByValue,
			},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodSucceeded,
		},
	}
}

func workspacePVC(name string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "exec"},
	}
}

func findActions(actions []k8stesting.Action, verb, resource string) []k8stesting.Action {
	var out []k8stesting.Action
	for _, a := range actions {
		if strings.EqualFold(a.GetVerb(), verb) && a.GetResource().Resource == resource {
			out = append(out, a)
		}
	}
	return out
}

func TestRunSuccess(t *testing.T) {
	ctx := context.Background()
	pod := succeededPod("task-pod-1")
	kube := k8sfake.NewSimpleClientset(pod, workspacePVC("workspace-agent-1"))
	exec := New(kube, "exec", execTestLogger())

	task := helmLintTask()
	var progressMessages []string
	res, err := exec.Run(ctx, task, map[string]any{"chart_path": "/workspace/chart"}, "workspace-agent-1",
		func(msg string) { progressMessages = append(progressMessages, msg) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.IsError {
		t.Errorf("IsError = true, want false")
	}
	// The fake clientset's log stream returns a canned body; it must have
	// been read from the task-runner container.
	if res.Output != "fake logs" {
		t.Errorf("Output = %q, want %q", res.Output, "fake logs")
	}
	if res.Truncated {
		t.Error("Truncated = true, want false")
	}
	if res.PodName != "task-pod-1" {
		t.Errorf("PodName = %q, want task-pod-1", res.PodName)
	}

	actions := kube.Actions()

	// Job creation.
	created := findActions(actions, "create", "jobs")
	if len(created) != 1 {
		t.Fatalf("create jobs actions = %d, want 1", len(created))
	}
	job, ok := created[0].(k8stesting.CreateActionImpl).GetObject().(*batchv1.Job)
	if !ok {
		t.Fatal("created action object is not a *batchv1.Job")
	}
	if job.GenerateName != "bura-task-helm-lint-" {
		t.Errorf("GenerateName = %q", job.GenerateName)
	}

	// Log retrieval targeted the task-runner container.
	logActions := findActions(actions, "get", "pods")
	var logOpts *corev1.PodLogOptions
	for _, a := range logActions {
		if a.GetSubresource() == "log" {
			logOpts, _ = a.(k8stesting.GenericActionImpl).GetValue().(*corev1.PodLogOptions)
		}
	}
	if logOpts == nil {
		t.Fatal("no pods/log get action recorded")
	}
	if logOpts.Container != ContainerName {
		t.Errorf("log container = %q, want %q", logOpts.Container, ContainerName)
	}

	// Job cleanup with background propagation.
	deleted := findActions(actions, "delete", "jobs")
	if len(deleted) != 1 {
		t.Fatalf("delete jobs actions = %d, want 1", len(deleted))
	}
	delOpts := deleted[0].(k8stesting.DeleteActionImpl).GetDeleteOptions()
	if delOpts.PropagationPolicy == nil || *delOpts.PropagationPolicy != metav1.DeletePropagationBackground {
		t.Errorf("PropagationPolicy = %v, want Background", delOpts.PropagationPolicy)
	}
}

func TestRunFailedPod(t *testing.T) {
	ctx := context.Background()
	pod := succeededPod("task-pod-1")
	pod.Status.Phase = corev1.PodFailed
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{
		{
			Name: ContainerName,
			State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{
					ExitCode: 2,
					Reason:   "Error",
					Message:  "helm: found problems",
				},
			},
		},
	}
	kube := k8sfake.NewSimpleClientset(pod, workspacePVC("workspace-agent-1"))
	exec := New(kube, "exec", execTestLogger())

	res, err := exec.Run(ctx, helmLintTask(), map[string]any{"chart_path": "chart"}, "workspace-agent-1", nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.IsError {
		t.Error("IsError = false, want true for a failed pod")
	}
	if res.Output != "fake logs" {
		t.Errorf("Output = %q, want the collected logs", res.Output)
	}
}

func TestRunTimeout(t *testing.T) {
	ctx := context.Background()
	// A pod that never reaches a terminal state.
	pod := succeededPod("task-pod-1")
	pod.Status.Phase = corev1.PodPending
	kube := k8sfake.NewSimpleClientset(pod, workspacePVC("workspace-agent-1"))
	exec := New(kube, "exec", execTestLogger())
	exec.pollInterval = 20 * time.Millisecond
	exec.timeoutGrace = 100 * time.Millisecond

	task := helmLintTask()
	task.Spec.TimeoutSeconds = int32Ptr(1)

	start := time.Now()
	res, err := exec.Run(ctx, task, map[string]any{"chart_path": "chart"}, "workspace-agent-1", nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.IsError {
		t.Error("IsError = false, want true for a timed-out run")
	}
	if !strings.Contains(res.Output, "timed out") {
		t.Errorf("Output = %q, want a timeout message", res.Output)
	}
	if elapsed > 10*time.Second {
		t.Errorf("Run took %v, expected it to honour the task timeout", elapsed)
	}

	// The job must still be cleaned up after a timeout.
	deleted := findActions(kube.Actions(), "delete", "jobs")
	if len(deleted) != 1 {
		t.Errorf("delete jobs actions = %d, want 1 after timeout", len(deleted))
	}
}

func TestRunClaimValidationBeforeScheduling(t *testing.T) {
	ctx := context.Background()

	t.Run("invalid claim name", func(t *testing.T) {
		kube := k8sfake.NewSimpleClientset()
		exec := New(kube, "exec", execTestLogger())
		_, err := exec.Run(ctx, helmLintTask(), map[string]any{"chart_path": "chart"}, "BAD_CLAIM", nil)
		if err == nil || !strings.Contains(err.Error(), "DNS-1123") {
			t.Errorf("Run with invalid claim = %v, want DNS-1123 validation error", err)
		}
		if len(findActions(kube.Actions(), "create", "jobs")) != 0 {
			t.Error("job was created despite an invalid workspace claim")
		}
	})

	t.Run("missing claim", func(t *testing.T) {
		kube := k8sfake.NewSimpleClientset()
		exec := New(kube, "exec", execTestLogger())
		_, err := exec.Run(ctx, helmLintTask(), map[string]any{"chart_path": "chart"}, "workspace-agent-1", nil)
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("Run with missing claim = %v, want not-found error", err)
		}
		if len(findActions(kube.Actions(), "create", "jobs")) != 0 {
			t.Error("job was created despite a missing workspace claim")
		}
	})
}

func TestRunWorkspaceDisabled(t *testing.T) {
	ctx := context.Background()
	enabled := false
	task := helmLintTask()
	task.Spec.Workspace.Enabled = &enabled

	// No PVC exists in the cluster; the run must still succeed because the
	// task does not mount a workspace.
	kube := k8sfake.NewSimpleClientset(succeededPod("task-pod-1"))
	exec := New(kube, "exec", execTestLogger())

	res, err := exec.Run(ctx, task, map[string]any{"chart_path": "chart"}, "", nil)
	if err != nil {
		t.Fatalf("Run with workspace disabled: %v", err)
	}
	if res.IsError {
		t.Errorf("IsError = true, want false")
	}
	// No PVC get action should have been recorded.
	for _, a := range kube.Actions() {
		if a.GetResource().Resource == "persistentvolumeclaims" {
			t.Error("PVC lookup recorded although the workspace is disabled")
		}
	}
}

func TestRunProgressTransitions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pod := succeededPod("task-pod-1")
	pod.Status.Phase = corev1.PodPending
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{
		{Name: ContainerName, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}},
	}
	kube := k8sfake.NewSimpleClientset(pod, workspacePVC("workspace-agent-1"))
	exec := New(kube, "exec", execTestLogger())
	exec.pollInterval = 20 * time.Millisecond

	task := helmLintTask()
	task.Spec.TimeoutSeconds = int32Ptr(30)

	type progressEvent struct {
		msg string
	}
	events := make(chan progressEvent, 32)
	done := make(chan *Result, 1)
	go func() {
		res, err := exec.Run(ctx, task, map[string]any{"chart_path": "chart"}, "workspace-agent-1",
			func(msg string) { events <- progressEvent{msg} })
		if err != nil {
			t.Errorf("Run: %v", err)
		}
		done <- res
	}()

	// Let the run discover the pod and start watching, then drive the pod
	// through Running -> Succeeded via the fake clientset's watch reactor.
	time.Sleep(200 * time.Millisecond)
	updated := pod.DeepCopy()
	updated.Status.Phase = corev1.PodRunning
	updated.Status.ContainerStatuses = []corev1.ContainerStatus{
		{Name: ContainerName, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
	}
	if _, err := kube.CoreV1().Pods("exec").Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update pod: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	final := updated.DeepCopy()
	final.Status.Phase = corev1.PodSucceeded
	if _, err := kube.CoreV1().Pods("exec").Update(ctx, final, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update pod: %v", err)
	}

	var res *Result
	select {
	case res = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not finish")
	}
	if res.IsError {
		t.Errorf("IsError = true, want false")
	}

	close(events)
	var messages []string
	for ev := range events {
		messages = append(messages, ev.msg)
	}
	joined := strings.Join(messages, "\n")
	if !strings.Contains(joined, "Pending") {
		t.Errorf("progress messages missing Pending: %q", joined)
	}
	if !strings.Contains(joined, "Running") {
		t.Errorf("progress messages missing Running: %q", joined)
	}
}

func TestRunNilTask(t *testing.T) {
	kube := k8sfake.NewSimpleClientset()
	exec := New(kube, "exec", execTestLogger())
	if _, err := exec.Run(context.Background(), nil, nil, "", nil); err == nil {
		t.Error("Run(nil task) = nil error, want error")
	}
}

func TestOutputFallbackHelpers(t *testing.T) {
	if got := fallback("", "task failed: boom"); got != "task failed: boom" {
		t.Errorf("fallback(empty) = %q, want the message", got)
	}
	if got := fallback("logs", "task failed: boom"); got != "logs" {
		t.Errorf("fallback(logs) = %q, want the logs", got)
	}

	task := helmLintTask()
	task.Spec.TimeoutSeconds = int32Ptr(7)
	got := timeoutOutput(task, "")
	if !strings.Contains(got, "timed out after 7 seconds") {
		t.Errorf("timeoutOutput(empty) = %q", got)
	}
	got = timeoutOutput(task, "partial logs")
	if !strings.Contains(got, "partial output") || !strings.HasSuffix(got, "partial logs") {
		t.Errorf("timeoutOutput(logs) = %q, want the message plus partial output", got)
	}
}
