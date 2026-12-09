package k8s

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"

	"github.com/bura-io/bura-mcp/internal/crd"
)

// maxBackoff caps the retry backoff of the watch loop.
const maxBackoff = 30 * time.Second

// TaskEventType classifies a change observed on a BuraRunTask.
type TaskEventType int

const (
	// TaskAdded is emitted when a BuraRunTask is created.
	TaskAdded TaskEventType = iota
	// TaskModified is emitted when a BuraRunTask is updated.
	TaskModified
	// TaskDeleted is emitted when a BuraRunTask is deleted.
	TaskDeleted
)

// String implements fmt.Stringer.
func (t TaskEventType) String() string {
	switch t {
	case TaskAdded:
		return "Added"
	case TaskModified:
		return "Modified"
	case TaskDeleted:
		return "Deleted"
	default:
		return fmt.Sprintf("TaskEventType(%d)", int(t))
	}
}

// TaskEvent is delivered to registry handlers for every observed change.
type TaskEvent struct {
	// Type is the kind of change.
	Type TaskEventType
	// Task is the BuraRunTask the change applies to. For TaskDeleted it is
	// the object as it existed at deletion time.
	Task *crd.BuraRunTask
}

// Registry keeps an in-memory snapshot of the BuraRunTask resources in a
// single namespace and streams change events from the API server.
type Registry struct {
	dynamic   dynamic.Interface
	namespace string
	log       *slog.Logger

	mu       sync.RWMutex
	tasks    map[string]*crd.BuraRunTask
	lastRV   string
	ready    chan struct{}
	readyOne sync.Once
}

// NewRegistry returns a Registry for the BuraRunTask resources in namespace.
func NewRegistry(dyn dynamic.Interface, namespace string, log *slog.Logger) *Registry {
	if log == nil {
		log = slog.Default()
	}
	return &Registry{
		dynamic:   dyn,
		namespace: namespace,
		log:       log,
		tasks:     make(map[string]*crd.BuraRunTask),
		ready:     make(chan struct{}),
	}
}

// Ready is closed once the registry has performed its initial list and
// established its first watch. It lets callers (and tests) know that no
// events will be missed from that point on.
func (r *Registry) Ready() <-chan struct{} {
	return r.ready
}

// Sync performs a full list of BuraRunTask resources and atomically replaces
// the registry snapshot.
func (r *Registry) Sync(ctx context.Context) error {
	list, err := r.dynamic.Resource(crd.BuraRunTaskResource).Namespace(r.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list buraruntasks in namespace %q: %w", r.namespace, err)
	}
	tasks := make(map[string]*crd.BuraRunTask, len(list.Items))
	for i := range list.Items {
		task, err := taskFromUnstructured(&list.Items[i])
		if err != nil {
			// A single malformed object must not block the whole snapshot.
			r.log.Error("skipping unconvertible BuraRunTask", "error", err)
			continue
		}
		tasks[task.Name] = task
	}
	r.mu.Lock()
	r.tasks = tasks
	r.lastRV = list.GetResourceVersion()
	r.mu.Unlock()
	r.log.Info("synced BuraRunTask registry", "namespace", r.namespace, "tasks", len(tasks))
	return nil
}

// Tasks returns a snapshot of all known tasks, sorted by name.
func (r *Registry) Tasks() []*crd.BuraRunTask {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*crd.BuraRunTask, 0, len(r.tasks))
	for _, task := range r.tasks {
		out = append(out, task)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns the task with the given name, if known.
func (r *Registry) Get(name string) (*crd.BuraRunTask, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	task, ok := r.tasks[name]
	return task, ok
}

// Run performs the initial Sync and then follows the API server watch,
// invoking handler for every add/change/delete event. It blocks until ctx is
// cancelled. Watch closures (periodic API server rotation, 410 Gone) and
// transient API errors are recovered by re-listing with exponential backoff.
func (r *Registry) Run(ctx context.Context, handler func(TaskEvent)) error {
	backoff := time.Second
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.Sync(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r.log.Error("BuraRunTask registry sync failed; retrying", "error", err, "retry_in", backoff.String())
			if !sleepWithContext(ctx, backoff) {
				return ctx.Err()
			}
			backoff = nextBackoff(backoff)
			continue
		}

		watcher, err := r.watch(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r.log.Error("BuraRunTask watch failed; retrying", "error", err, "retry_in", backoff.String())
			if !sleepWithContext(ctx, backoff) {
				return ctx.Err()
			}
			backoff = nextBackoff(backoff)
			continue
		}
		backoff = time.Second
		r.readyOne.Do(func() { close(r.ready) })
		r.log.Info("watching BuraRunTasks", "namespace", r.namespace)

		// consume returns when the watch channel closes (normal rotation) or
		// errors; the loop around re-lists and re-watches in both cases.
		if err := r.consume(ctx, watcher, handler); err != nil && ctx.Err() == nil {
			r.log.Error("BuraRunTask watch interrupted; resyncing", "error", err)
		}
	}
}

func (r *Registry) watch(ctx context.Context) (watch.Interface, error) {
	r.mu.RLock()
	rv := r.lastRV
	r.mu.RUnlock()
	return r.dynamic.Resource(crd.BuraRunTaskResource).Namespace(r.namespace).
		Watch(ctx, metav1.ListOptions{ResourceVersion: rv})
}

func (r *Registry) consume(ctx context.Context, watcher watch.Interface, handler func(TaskEvent)) error {
	defer watcher.Stop()
	events := watcher.ResultChan()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-events:
			if !ok {
				// The API server closed the watch channel; resync from a
				// fresh list to pick up the current resource version.
				return nil
			}
			r.handleEvent(event, handler)
		}
	}
}

func (r *Registry) handleEvent(event watch.Event, handler func(TaskEvent)) {
	task, err := taskFromUnstructuredEvent(event.Object)
	if err != nil {
		r.log.Error("converting watched BuraRunTask", "error", err)
		return
	}
	switch event.Type {
	case watch.Added, watch.Modified:
		r.mu.Lock()
		r.tasks[task.Name] = task
		r.mu.Unlock()
		eventType := TaskModified
		if event.Type == watch.Added {
			eventType = TaskAdded
		}
		handler(TaskEvent{Type: eventType, Task: task})
	case watch.Deleted:
		r.mu.Lock()
		delete(r.tasks, task.Name)
		r.mu.Unlock()
		handler(TaskEvent{Type: TaskDeleted, Task: task})
	case watch.Bookmark:
		// Resource-version bookmarks carry no object changes.
	}
}

// taskFromUnstructuredEvent converts a watched object into a typed
// BuraRunTask.
func taskFromUnstructuredEvent(obj runtime.Object) (*crd.BuraRunTask, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil, fmt.Errorf("watch event object is %T, want *unstructured.Unstructured", obj)
	}
	return taskFromUnstructured(u)
}

// taskFromUnstructured converts an unstructured object into a typed
// BuraRunTask.
func taskFromUnstructured(u *unstructured.Unstructured) (*crd.BuraRunTask, error) {
	task := &crd.BuraRunTask{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, task); err != nil {
		return nil, fmt.Errorf("convert BuraRunTask %s/%s: %w", u.GetNamespace(), u.GetName(), err)
	}
	if task.TypeMeta.APIVersion == "" && task.TypeMeta.Kind == "" {
		task.TypeMeta = metav1.TypeMeta{
			APIVersion: crd.SchemeGroupVersion.String(),
			Kind:       crd.Kind,
		}
	}
	return task, nil
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func nextBackoff(d time.Duration) time.Duration {
	if d >= maxBackoff {
		return maxBackoff
	}
	return d * 2
}
