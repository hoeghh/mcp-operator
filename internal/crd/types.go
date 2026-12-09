package crd

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Defaults applied by the API server through the CRD schema (see
// deploy/crd/buraruntask-crd.yaml). They are re-applied by the getters below
// so behaviour is identical even for objects that bypass schema defaulting
// (for example objects seeded through a fake clientset).
const (
	// DefaultTimeoutSeconds is the default maximum runtime of a task.
	DefaultTimeoutSeconds int32 = 300
	// DefaultTTLSecondsAfterFinished is the default cleanup TTL of the
	// batch/v1 Job spawned for a task.
	DefaultTTLSecondsAfterFinished int32 = 60
	// DefaultMaxOutputBytes is the default tail-truncation limit applied to
	// task stdout/stderr before it is returned to the agent.
	DefaultMaxOutputBytes int64 = 32768
	// DefaultWorkspaceMountPath is the default path at which the caller's
	// workspace PVC is mounted inside the task container.
	DefaultWorkspaceMountPath string = "/workspace"
)

// Parameter types accepted in spec.parameters. They map one-to-one onto JSON
// Schema types used in the MCP tool inputSchema.
const (
	ParameterTypeString  = "string"
	ParameterTypeInteger = "integer"
	ParameterTypeBoolean = "boolean"
)

var (
	// toolNameRegex matches MCP tool names: 1-64 characters, starting with an
	// alphanumeric, followed by alphanumerics, '_' or '-'.
	toolNameRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

	// identifierRegex matches parameter names and environment variable names.
	// Restricting both to Go/shell identifier shapes keeps values safe to
	// inject into the task container's environment.
	identifierRegex = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// +kubebuilder:object:root=true

// BuraRunTask describes a single MCP tool backed by a Kubernetes Job. Every
// BuraRunTask in the watched namespace is exposed as one MCP tool.
type BuraRunTask struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec BuraRunTaskSpec `json:"spec"`
}

// +kubebuilder:object:root=true

// BuraRunTaskList is a collection of BuraRunTask resources.
type BuraRunTaskList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []BuraRunTask `json:"items"`
}

// BuraRunTaskSpec is the desired state of a BuraRunTask.
type BuraRunTaskSpec struct {
	// ToolName is the MCP tool name exposed to agents (e.g. helm_lint).
	ToolName string `json:"toolName"`

	// Description is the tool description shown to the LLM so it knows when
	// and how to call the tool.
	Description string `json:"description"`

	// TimeoutSeconds is the maximum runtime before the MCP server cancels
	// and cleans up the Job. Defaults to 300.
	TimeoutSeconds *int32 `json:"timeoutSeconds,omitempty"`

	// TTLSecondsAfterFinished is the cleanup TTL applied to the batch/v1 Job.
	// Defaults to 60.
	TTLSecondsAfterFinished *int32 `json:"ttlSecondsAfterFinished,omitempty"`

	// MaxOutputBytes is the tail-truncation limit for stdout/stderr returned
	// to the agent. Defaults to 32768.
	MaxOutputBytes *int64 `json:"maxOutputBytes,omitempty"`

	// Workspace controls how the caller's workspace PVC is mounted into the
	// task container.
	Workspace *Workspace `json:"workspace,omitempty"`

	// Parameters are the typed inputs converted into the MCP tool's
	// inputSchema and injected into the task container as environment
	// variables.
	Parameters []Parameter `json:"parameters,omitempty"`

	// Runner describes the container image and Kubernetes settings used to
	// execute the task.
	Runner Runner `json:"runner"`
}

// Workspace configures the mount of the calling agent's RWX workspace PVC.
type Workspace struct {
	// Enabled controls whether the agent's workspace PVC is mounted.
	// Defaults to true.
	Enabled *bool `json:"enabled,omitempty"`

	// MountPath is the mount path inside the task container.
	// Defaults to "/workspace".
	MountPath *string `json:"mountPath,omitempty"`

	// ReadOnly mounts the PVC read-only when the task does not need to write
	// files. Defaults to true.
	ReadOnly *bool `json:"readOnly,omitempty"`

	// SubPath is an optional relative subpath within the PVC.
	SubPath *string `json:"subPath,omitempty"`
}

// Parameter is a typed tool input.
type Parameter struct {
	// Name is the parameter key in MCP tool arguments.
	Name string `json:"name"`

	// Type is the JSON Schema type: "string", "integer" or "boolean".
	Type string `json:"type"`

	// Description is the parameter description shown to the LLM.
	Description string `json:"description"`

	// Required marks the parameter as required in the JSON Schema.
	// Defaults to false.
	Required *bool `json:"required,omitempty"`

	// Default is the value used when the caller omits the parameter.
	Default *string `json:"default,omitempty"`

	// EnvVar is the environment variable name injected into the task
	// container.
	EnvVar string `json:"envVar"`
}

// Runner describes how the task Job executes.
type Runner struct {
	// Image is the container image to run.
	Image string `json:"image"`

	// Command overrides the container entrypoint.
	Command []string `json:"command,omitempty"`

	// Args are the container arguments.
	Args []string `json:"args,omitempty"`

	// ServiceAccountName is a dedicated ServiceAccount for least-privilege
	// execution.
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// SecurityContext holds pod/container security settings.
	SecurityContext *RunnerSecurityContext `json:"securityContext,omitempty"`

	// Resources holds standard Kubernetes requests and limits.
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`
}

// RunnerSecurityContext holds the security settings applied to the task pod
// and container.
type RunnerSecurityContext struct {
	// RunAsUser is the UID the task container runs as. When set, the pod
	// securityContext also enforces runAsNonRoot.
	RunAsUser *int64 `json:"runAsUser,omitempty"`

	// FSGroup is the GID applied to mounted volumes (e.g. the workspace PVC).
	FSGroup *int64 `json:"fsGroup,omitempty"`
}

// GetTimeoutSeconds returns the effective task timeout, applying the default.
func (s *BuraRunTaskSpec) GetTimeoutSeconds() int32 {
	if s.TimeoutSeconds != nil && *s.TimeoutSeconds > 0 {
		return *s.TimeoutSeconds
	}
	return DefaultTimeoutSeconds
}

// GetTTLSecondsAfterFinished returns the effective Job cleanup TTL, applying
// the default. An explicit 0 (immediate cleanup) is honoured.
func (s *BuraRunTaskSpec) GetTTLSecondsAfterFinished() int32 {
	if s.TTLSecondsAfterFinished != nil && *s.TTLSecondsAfterFinished >= 0 {
		return *s.TTLSecondsAfterFinished
	}
	return DefaultTTLSecondsAfterFinished
}

// GetMaxOutputBytes returns the effective output truncation limit, applying
// the default.
func (s *BuraRunTaskSpec) GetMaxOutputBytes() int64 {
	if s.MaxOutputBytes != nil && *s.MaxOutputBytes > 0 {
		return *s.MaxOutputBytes
	}
	return DefaultMaxOutputBytes
}

// IsEnabled reports whether the workspace PVC should be mounted. A nil
// workspace section defaults to enabled.
func (w *Workspace) IsEnabled() bool {
	if w == nil {
		return true
	}
	if w.Enabled != nil {
		return *w.Enabled
	}
	return true
}

// GetMountPath returns the workspace mount path, applying the default.
func (w *Workspace) GetMountPath() string {
	if w == nil || w.MountPath == nil || *w.MountPath == "" {
		return DefaultWorkspaceMountPath
	}
	return *w.MountPath
}

// GetReadOnly reports whether the workspace PVC is mounted read-only. A nil
// workspace section defaults to read-only.
func (w *Workspace) GetReadOnly() bool {
	if w == nil {
		return true
	}
	if w.ReadOnly != nil {
		return *w.ReadOnly
	}
	return true
}

// GetSubPath returns the workspace subPath, or "" when unset.
func (w *Workspace) GetSubPath() string {
	if w == nil || w.SubPath == nil {
		return ""
	}
	return *w.SubPath
}

// IsRequired reports whether the parameter is required in the JSON Schema.
func (p *Parameter) IsRequired() bool {
	return p != nil && p.Required != nil && *p.Required
}

// Validate checks the spec for conditions that would otherwise surface as
// confusing API server or container failures. It is enforced both when a tool
// is registered and again when a Job is built.
func (s *BuraRunTaskSpec) Validate() error {
	if !toolNameRegex.MatchString(s.ToolName) {
		return fmt.Errorf("toolName %q is invalid: must be 1-64 characters, start with an alphanumeric and contain only letters, digits, '_' or '-'", s.ToolName)
	}
	if strings.TrimSpace(s.Description) == "" {
		return errors.New("description must not be empty")
	}
	if s.Runner.Image == "" {
		return errors.New("runner.image must not be empty")
	}

	seenNames := make(map[string]bool, len(s.Parameters))
	seenEnvVars := make(map[string]bool, len(s.Parameters))
	for i := range s.Parameters {
		p := &s.Parameters[i]
		if !identifierRegex.MatchString(p.Name) {
			return fmt.Errorf("parameters[%d].name %q is invalid: must be a non-empty identifier ([A-Za-z_][A-Za-z0-9_]*)", i, p.Name)
		}
		if seenNames[p.Name] {
			return fmt.Errorf("duplicate parameter %q", p.Name)
		}
		seenNames[p.Name] = true
		switch p.Type {
		case ParameterTypeString, ParameterTypeInteger, ParameterTypeBoolean:
		default:
			return fmt.Errorf("parameters[%d].type %q is invalid: must be one of string, integer, boolean", i, p.Type)
		}
		if strings.TrimSpace(p.Description) == "" {
			return fmt.Errorf("parameters[%d].description must not be empty", i)
		}
		if !identifierRegex.MatchString(p.EnvVar) {
			return fmt.Errorf("parameters[%d].envVar %q is invalid: must be a non-empty identifier ([A-Za-z_][A-Za-z0-9_]*)", i, p.EnvVar)
		}
		if seenEnvVars[p.EnvVar] {
			return fmt.Errorf("parameters %q and an earlier parameter both inject envVar %q", p.Name, p.EnvVar)
		}
		seenEnvVars[p.EnvVar] = true
	}

	if w := s.Workspace; w != nil {
		mountPath := w.GetMountPath()
		if !strings.HasPrefix(mountPath, "/") {
			return fmt.Errorf("workspace.mountPath %q must be an absolute path", mountPath)
		}
		if subPath := w.GetSubPath(); subPath != "" {
			if err := validateSubPath(subPath); err != nil {
				return fmt.Errorf("workspace: %w", err)
			}
		}
	}
	return nil
}

// validateSubPath rejects subPaths that could escape the PVC or that the API
// server would refuse.
func validateSubPath(subPath string) error {
	if strings.HasPrefix(subPath, "/") {
		return fmt.Errorf("subPath %q must be a relative path", subPath)
	}
	for _, elem := range strings.Split(subPath, "/") {
		if elem == ".." {
			return fmt.Errorf("subPath %q must not contain %q", subPath, "..")
		}
	}
	if cleaned := path.Clean(subPath); cleaned != subPath {
		return fmt.Errorf("subPath %q must be a clean relative path (got %q after cleaning)", subPath, cleaned)
	}
	return nil
}
