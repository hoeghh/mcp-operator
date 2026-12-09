// Package executor runs BuraRunTask-backed batch/v1 Jobs: it builds the Job
// from the custom resource, follows the spawned pod and job through the
// Kubernetes Watch API, reports progress, collects the task container's logs
// and cleans the Job up afterwards.
package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/bura-io/bura-mcp/internal/crd"
	"github.com/bura-io/bura-mcp/internal/k8s"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
)

const (
	defaultPollInterval = 500 * time.Millisecond
	defaultTimeoutGrace = 30 * time.Second
	// defaultCaptureLimit bounds how much log output is buffered in memory
	// before truncation; tasks producing more than this are warned about.
	defaultCaptureLimit = 64 << 20 // 64 MiB
	// logReadTimeout bounds the log retrieval call itself. It is derived
	// from the caller's context with cancellation detached, so logs are
	// still collected when the task timeout has already fired.
	logReadTimeout = 30 * time.Second
	// cleanupTimeout bounds the post-run Job deletion.
	cleanupTimeout = 15 * time.Second
)

// ProgressFunc is invoked as the spawned Job's pod transitions between
// states (Pending -> ContainerCreating -> Running -> Succeeded/Failed).
type ProgressFunc func(message string)

// Result is the outcome of a single tool execution.
type Result struct {
	// JobName is the name of the batch/v1 Job that ran the task.
	JobName string
	// PodName is the name of the pod that ran the task container.
	PodName string
	// Output is the task-runner container's log, tail-truncated to the
	// task's maxOutputBytes.
	Output string
	// IsError is true when the Job failed or timed out.
	IsError bool
	// Truncated is true when Output was trimmed to maxOutputBytes.
	Truncated bool
}

// Executor runs BuraRunTask-backed Jobs in a fixed execution namespace.
type Executor struct {
	kube      kubernetes.Interface
	namespace string
	log       *slog.Logger

	// pollInterval is how often pod/job state is re-checked directly. It
	// bounds the delay between a state change and its detection when a
	// watch event is missed or a watch channel is closed by the API server.
	pollInterval time.Duration
	// timeoutGrace is extra time beyond spec.timeoutSeconds used for log
	// collection and cleanup after the deadline fires.
	timeoutGrace time.Duration
	// captureLimit bounds in-memory log buffering (see readLogs).
	captureLimit int64
}

// New returns an Executor that creates Jobs in namespace.
func New(kube kubernetes.Interface, namespace string, log *slog.Logger) *Executor {
	if log == nil {
		log = slog.Default()
	}
	return &Executor{
		kube:         kube,
		namespace:    namespace,
		log:          log,
		pollInterval: defaultPollInterval,
		timeoutGrace: defaultTimeoutGrace,
		captureLimit: defaultCaptureLimit,
	}
}

// completion is the terminal state observed for a task run.
type completion struct {
	podName string
	phase   corev1.PodPhase
	message string
}

// Run executes task with the given validated arguments, mounting
// workspaceClaim as the agent's workspace when the task enables it. progress,
// when non-nil, is invoked as the pod transitions. It returns the collected
// result; a non-nil error means the execution itself could not be carried out
// (for example the Job could not be created), as opposed to the task failing,
// which is reported through Result.IsError.
func (e *Executor) Run(
	ctx context.Context,
	task *crd.BuraRunTask,
	arguments map[string]any,
	workspaceClaim string,
	progress ProgressFunc,
) (*Result, error) {
	if task == nil {
		return nil, errors.New("task is nil")
	}
	if progress == nil {
		progress = func(string) {}
	}

	timeout := time.Duration(task.Spec.GetTimeoutSeconds()) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout+e.timeoutGrace)
	defer cancel()

	job, err := buildJob(task, arguments, workspaceClaim, e.namespace)
	if err != nil {
		return nil, err
	}

	// The workspace PVC must exist before the Job is scheduled: Kubernetes
	// cannot mount a claim from another namespace.
	if task.Spec.Workspace.IsEnabled() {
		if err := k8s.EnsureClaimExists(ctx, e.kube, e.namespace, workspaceClaim); err != nil {
			return nil, err
		}
	}

	created, err := e.kube.BatchV1().Jobs(e.namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("create job for task %q: %w", task.Name, err)
	}
	e.log.Info("created task job",
		"job", created.Name, "task", task.Name, "tool", task.Spec.ToolName,
		"timeout", timeout.String())

	comp, compErr := e.awaitCompletion(runCtx, created, task, progress)

	// Log retrieval uses a context detached from the (possibly exhausted)
	// run context so partial output survives a timeout.
	logCtx, logCancel := context.WithTimeout(context.WithoutCancel(ctx), logReadTimeout)
	output, truncated, logErr := e.collectLogs(logCtx, podNameOf(comp), task)
	logCancel()
	if logErr != nil {
		e.log.Warn("collect task logs", "job", created.Name, "error", logErr)
	}

	// Cleanup: delete the Job once logs are retrieved. ttlSecondsAfterFinished
	// remains as a safety net. Best effort: a failed delete must not mask the
	// task outcome.
	e.cleanup(created.Name)

	result := &Result{
		JobName:   created.Name,
		PodName:   podNameOf(comp),
		Output:    output,
		Truncated: truncated,
	}
	switch {
	case compErr != nil && !errors.Is(compErr, context.Canceled) && !errors.Is(compErr, context.DeadlineExceeded):
		return nil, fmt.Errorf("await task completion: %w", compErr)
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		result.IsError = true
		result.Output = timeoutOutput(task, output)
	case comp != nil && comp.phase == corev1.PodFailed:
		result.IsError = true
		result.Output = fallback(output, fmt.Sprintf("task failed: %s", comp.message))
	case comp != nil && comp.phase == corev1.PodSucceeded:
		result.IsError = false
		result.Output = fallback(output, "(task produced no output)")
	case comp != nil:
		// Job-level terminal state without a pod (e.g. the pod was already
		// gone): trust the job status.
		result.IsError = comp.phase != corev1.PodSucceeded
		result.Output = fallback(output, comp.message)
	default:
		// The caller's context was cancelled (client disconnected) or the
		// run ended without an observable terminal state.
		result.IsError = true
		result.Output = fallback(output, "task execution was interrupted")
	}
	if result.Output == "" {
		result.Output = "(task produced no output)"
	}
	e.log.Info("task run finished",
		"job", created.Name, "task", task.Name,
		"isError", result.IsError, "truncated", result.Truncated)
	return result, nil
}

func podNameOf(comp *completion) string {
	if comp == nil {
		return ""
	}
	return comp.podName
}

func fallback(output, message string) string {
	if output != "" {
		return output
	}
	return message
}

func timeoutOutput(task *crd.BuraRunTask, logs string) string {
	msg := fmt.Sprintf("task timed out after %d seconds and was cancelled by the server",
		task.Spec.GetTimeoutSeconds())
	if logs == "" {
		return msg
	}
	return msg + "\n\n--- partial output ---\n" + logs
}

// awaitCompletion discovers the Job's pod and follows it (and the Job) until
// a terminal state is reached or ctx is done.
func (e *Executor) awaitCompletion(
	ctx context.Context,
	job *batchv1.Job,
	task *crd.BuraRunTask,
	progress ProgressFunc,
) (*completion, error) {
	selector := podSelectorFor(task.Name)

	// Phase 1: discover the pod. The Job controller creates it asynchronously,
	// so poll until it appears.
	for {
		pods, err := e.kube.CoreV1().Pods(e.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return nil, fmt.Errorf("list pods for job %q: %w", job.Name, err)
		}
		if pod := pickPod(pods.Items, job); pod != nil {
			e.log.Info("discovered task pod", "job", job.Name, "pod", pod.Name)
			if terminalPhase(pod.Status.Phase) {
				return &completion{
					podName: pod.Name,
					phase:   pod.Status.Phase,
					message: podFailureMessage(pod),
				}, nil
			}
			progress(fmt.Sprintf("pod %s is %s%s", pod.Name, pod.Status.Phase, reasonSuffix(pod)))
			return e.watchCompletion(ctx, job, task, pod, selector, progress)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(e.pollInterval):
		}
	}
}

// watchCompletion follows the pod and the job through the Kubernetes Watch
// API. Direct state checks run on a ticker as well, so a closed watch channel
// or a missed event can never stall completion detection.
func (e *Executor) watchCompletion(
	ctx context.Context,
	job *batchv1.Job,
	task *crd.BuraRunTask,
	pod *corev1.Pod,
	selector string,
	progress ProgressFunc,
) (*completion, error) {
	podWatcher, err := e.kube.CoreV1().Pods(e.namespace).Watch(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("watch pods for job %q: %w", job.Name, err)
	}
	defer podWatcher.Stop()
	jobWatcher, err := e.kube.BatchV1().Jobs(e.namespace).Watch(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("watch job %q: %w", job.Name, err)
	}
	defer jobWatcher.Stop()

	lastPhase := string(pod.Status.Phase)
	podEvents := podWatcher.ResultChan()
	jobEvents := jobWatcher.ResultChan()
	ticker := time.NewTicker(e.pollInterval)
	defer ticker.Stop()

	for {
		if comp, done, err := e.checkState(ctx, job, selector, &lastPhase, progress); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		} else if done {
			return comp, nil
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case event, ok := <-podEvents:
			if !ok {
				podEvents = nil
				break
			}
			if comp, done := handlePodEvent(event, pod.Name, &lastPhase, progress); done {
				return comp, nil
			}
		case event, ok := <-jobEvents:
			if !ok {
				jobEvents = nil
				break
			}
			if comp, done := handleJobEvent(event, job.Name); done {
				return comp, nil
			}
		case <-ticker.C:
			// Loop around for a direct state check.
		}
	}
}

// checkState reads the job and pod state directly (List/Get) and reports a
// completion when either reached a terminal state. It also emits progress for
// observed phase changes.
func (e *Executor) checkState(
	ctx context.Context,
	job *batchv1.Job,
	selector string,
	lastPhase *string,
	progress ProgressFunc,
) (*completion, bool, error) {
	fetchedJob, err := e.kube.BatchV1().Jobs(e.namespace).Get(ctx, job.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			// The Job vanished before completing (external deletion or an
			// unexpectedly short TTL): resolve the run as failed.
			return &completion{phase: corev1.PodFailed, message: "job was deleted before completion"}, true, nil
		}
		return nil, false, fmt.Errorf("get job %q: %w", job.Name, err)
	}
	pods, err := e.kube.CoreV1().Pods(e.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, false, fmt.Errorf("list pods for job %q: %w", job.Name, err)
	}

	// The pod is the source of truth for logs: prefer a terminal pod over a
	// terminal job status.
	if pod := pickPod(pods.Items, fetchedJob); pod != nil {
		if terminalPhase(pod.Status.Phase) {
			return &completion{
				podName: pod.Name,
				phase:   pod.Status.Phase,
				message: podFailureMessage(pod),
			}, true, nil
		}
		if string(pod.Status.Phase) != *lastPhase {
			*lastPhase = string(pod.Status.Phase)
			progress(fmt.Sprintf("pod %s is %s%s", pod.Name, pod.Status.Phase, reasonSuffix(pod)))
		}
	}

	if comp, done := jobCompletion(fetchedJob); done {
		if comp.podName == "" {
			if pod := pickPod(pods.Items, fetchedJob); pod != nil {
				comp.podName = pod.Name
			}
		}
		return comp, true, nil
	}
	return nil, false, nil
}

func handlePodEvent(event watch.Event, podName string, lastPhase *string, progress ProgressFunc) (*completion, bool) {
	pod, ok := event.Object.(*corev1.Pod)
	if !ok || pod.Name != podName {
		return nil, false
	}
	if terminalPhase(pod.Status.Phase) {
		return &completion{
			podName: pod.Name,
			phase:   pod.Status.Phase,
			message: podFailureMessage(pod),
		}, true
	}
	if string(pod.Status.Phase) != *lastPhase {
		*lastPhase = string(pod.Status.Phase)
		progress(fmt.Sprintf("pod %s is %s%s", pod.Name, pod.Status.Phase, reasonSuffix(pod)))
	}
	return nil, false
}

func handleJobEvent(event watch.Event, jobName string) (*completion, bool) {
	job, ok := event.Object.(*batchv1.Job)
	if !ok || job.Name != jobName {
		return nil, false
	}
	return jobCompletion(job)
}

// jobCompletion maps a Job's status to a terminal completion. A Job that
// completed or failed without a terminal pod (for example because the pod was
// already garbage collected) still resolves the run.
func jobCompletion(job *batchv1.Job) (*completion, bool) {
	for _, cond := range job.Status.Conditions {
		switch cond.Type {
		case batchv1.JobComplete:
			return &completion{phase: corev1.PodSucceeded, message: "job completed"}, true
		case batchv1.JobFailed:
			message := cond.Message
			if cond.Reason != "" {
				if message != "" {
					message = fmt.Sprintf("%s: %s", cond.Reason, message)
				} else {
					message = cond.Reason
				}
			}
			if message == "" {
				message = "job failed"
			}
			return &completion{phase: corev1.PodFailed, message: message}, true
		}
	}
	if job.Status.Succeeded > 0 {
		return &completion{phase: corev1.PodSucceeded, message: "job completed"}, true
	}
	if job.Status.Failed > 0 {
		return &completion{phase: corev1.PodFailed, message: fmt.Sprintf("job failed after %d attempt(s)", job.Status.Failed)}, true
	}
	return nil, false
}

// pickPod selects the pod belonging to job from a list of label-matching
// pods. When the Job carries a UID (always true against a real API server),
// pods are matched through their owner reference so that concurrent calls to
// the same tool never cross streams.
func pickPod(pods []corev1.Pod, job *batchv1.Job) *corev1.Pod {
	var best *corev1.Pod
	for i := range pods {
		pod := &pods[i]
		if job != nil && job.Labels != nil {
			if pod.Labels[LabelTask] != job.Labels[LabelTask] ||
				pod.Labels[LabelManagedBy] != job.Labels[LabelManagedBy] {
				continue
			}
		}
		if job != nil && job.UID != "" {
			owned := false
			for _, ref := range pod.OwnerReferences {
				if ref.UID == job.UID {
					owned = true
					break
				}
			}
			if !owned {
				continue
			}
		}
		if best == nil || pod.CreationTimestamp.After(best.CreationTimestamp.Time) {
			best = pod
		}
	}
	return best
}

func terminalPhase(phase corev1.PodPhase) bool {
	return phase == corev1.PodSucceeded || phase == corev1.PodFailed
}

// reasonSuffix renders the container waiting/terminated reason (for example
// ContainerCreating) for progress messages.
func reasonSuffix(pod *corev1.Pod) string {
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name != ContainerName {
			continue
		}
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			if cs.State.Waiting.Message != "" {
				return fmt.Sprintf(" (%s: %s)", cs.State.Waiting.Reason, cs.State.Waiting.Message)
			}
			return fmt.Sprintf(" (%s)", cs.State.Waiting.Reason)
		}
		if cs.State.Terminated != nil && cs.State.Terminated.Reason != "" {
			return fmt.Sprintf(" (%s)", cs.State.Terminated.Reason)
		}
	}
	if pod.Status.Reason != "" {
		return fmt.Sprintf(" (%s)", pod.Status.Reason)
	}
	return ""
}

// podFailureMessage extracts a human-readable failure reason from a pod.
func podFailureMessage(pod *corev1.Pod) string {
	if pod.Status.Message != "" {
		return pod.Status.Message
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name != ContainerName || cs.State.Terminated == nil {
			continue
		}
		if cs.State.Terminated.Message != "" {
			return cs.State.Terminated.Message
		}
		if cs.State.Terminated.Reason != "" {
			return cs.State.Terminated.Reason
		}
		if cs.State.Terminated.ExitCode != 0 {
			return fmt.Sprintf("container %q exited with code %d", cs.Name, cs.State.Terminated.ExitCode)
		}
	}
	return ""
}

// collectLogs reads the task-runner container's logs for podName, applying
// the task's maxOutputBytes truncation. An empty podName (no pod was ever
// observed) yields empty output without error.
func (e *Executor) collectLogs(ctx context.Context, podName string, task *crd.BuraRunTask) (output string, truncated bool, err error) {
	if podName == "" {
		return "", false, nil
	}
	// Read logs specifically from the task-runner container, ignoring any
	// service mesh sidecar that may share the pod.
	req := e.kube.CoreV1().Pods(e.namespace).GetLogs(podName, &corev1.PodLogOptions{
		Container: ContainerName,
	})
	stream, err := req.Stream(ctx)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// The pod (and its logs) are already gone; nothing to collect.
			return "", false, nil
		}
		return "", false, fmt.Errorf("open log stream for pod %q: %w", podName, err)
	}
	defer stream.Close()

	data, capped, err := readLogs(stream, e.captureLimit)
	if err != nil {
		return "", false, err
	}
	output, truncated = formatOutput(data, capped, task.Spec.GetMaxOutputBytes())
	return output, truncated, nil
}

// cleanup deletes the spawned Job with background propagation. It is best
// effort: ttlSecondsAfterFinished remains as a safety net.
func (e *Executor) cleanup(jobName string) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	propagation := metav1.DeletePropagationBackground
	err := e.kube.BatchV1().Jobs(e.namespace).Delete(ctx, jobName, metav1.DeleteOptions{
		PropagationPolicy: &propagation,
	})
	if err != nil && !apierrors.IsNotFound(err) {
		e.log.Warn("delete task job", "job", jobName, "error", err)
		return
	}
	e.log.Info("deleted task job", "job", jobName)
}
