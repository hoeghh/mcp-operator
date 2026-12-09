package executor

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/bura-io/bura-mcp/internal/crd"
	"github.com/bura-io/bura-mcp/internal/k8s"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// ContainerName is the name of the container that runs the task. Logs
	// are always read from this container so that any service-mesh sidecar
	// is ignored.
	ContainerName = "task-runner"

	// LabelTask and LabelManagedBy are set on both the Job and its pod
	// template so that executor-owned objects can be found again.
	LabelTask      = "bura.io/task"
	LabelManagedBy = "bura.io/managed-by"

	// ManagedByValue is the value of the bura.io/managed-by label.
	ManagedByValue = "bura-mcp"

	// jobNamePrefix is the generateName prefix of spawned Jobs.
	jobNamePrefix = "bura-task-"

	// maxJobNameToolChars bounds the tool-name portion of the generated Job
	// name so the API server's random suffix still fits within the 253
	// character name limit.
	maxJobNameToolChars = 48

	// workspaceVolumeName is the name of the workspace volume in the pod
	// spec.
	workspaceVolumeName = "workspace"
)

// envVarNameRegex matches safe environment variable names (Go/shell
// identifier shape). Parameter and envVar names are validated against this
// before anything is injected into the task container.
var envVarNameRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// buildJob constructs the batch/v1 Job that runs task with the given
// validated arguments. workspaceClaim is the caller's PVC name and is only
// used when the task's workspace section is enabled. namespace is the
// execution namespace the Job is created in.
func buildJob(task *crd.BuraRunTask, arguments map[string]any, workspaceClaim, namespace string) (*batchv1.Job, error) {
	if err := task.Spec.Validate(); err != nil {
		return nil, fmt.Errorf("invalid BuraRunTask %q: %w", task.Name, err)
	}

	workspace := task.Spec.Workspace
	claim := ""
	if workspace.IsEnabled() {
		if err := k8s.ValidateClaimName(workspaceClaim); err != nil {
			return nil, fmt.Errorf("workspace is enabled for task %q but no valid workspace claim was provided: %w", task.Name, err)
		}
		claim = workspaceClaim
	}

	env, err := buildEnv(&task.Spec, arguments)
	if err != nil {
		return nil, err
	}

	labels := map[string]string{
		LabelTask:      labelValue(task.Name),
		LabelManagedBy: ManagedByValue,
	}

	podSpec := corev1.PodSpec{
		RestartPolicy: corev1.RestartPolicyNever,
		Containers: []corev1.Container{
			{
				Name:    ContainerName,
				Image:   task.Spec.Runner.Image,
				Command: task.Spec.Runner.Command,
				Args:    task.Spec.Runner.Args,
				Env:     env,
			},
		},
	}
	if sa := task.Spec.Runner.ServiceAccountName; sa != "" {
		podSpec.ServiceAccountName = sa
	}
	applySecurityContext(&podSpec, task.Spec.Runner.SecurityContext)
	applyWorkspace(&podSpec, workspace, claim)
	if res := task.Spec.Runner.Resources; res != nil {
		podSpec.Containers[0].Resources = *res
	}

	timeout := int64(task.Spec.GetTimeoutSeconds())
	ttl := task.Spec.GetTTLSecondsAfterFinished()
	backoffLimit := int32(0)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: jobNamePrefixFor(task.Spec.ToolName),
			Namespace:    namespace,
			Labels:       labels,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoffLimit,
			ActiveDeadlineSeconds:   &timeout,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
				},
				Spec: podSpec,
			},
		},
	}, nil
}

// applySecurityContext wires runner.securityContext onto the pod and the
// task container. runAsNonRoot is enforced whenever an explicit runAsUser is
// given; images that already run as a non-root user need no securityContext
// at all.
func applySecurityContext(podSpec *corev1.PodSpec, sc *crd.RunnerSecurityContext) {
	if sc == nil {
		return
	}
	podSC := &corev1.PodSecurityContext{}
	modified := false
	if sc.FSGroup != nil {
		podSC.FSGroup = sc.FSGroup
		modified = true
	}
	if sc.RunAsUser != nil {
		runAsNonRoot := true
		podSC.RunAsNonRoot = &runAsNonRoot
		podSpec.Containers[0].SecurityContext = &corev1.SecurityContext{
			RunAsUser: sc.RunAsUser,
		}
		modified = true
	}
	if modified {
		podSpec.SecurityContext = podSC
	}
}

// applyWorkspace mounts the caller's workspace PVC into the pod spec using
// the standard PersistentVolumeClaimVolumeSource, respecting readOnly and
// subPath.
func applyWorkspace(podSpec *corev1.PodSpec, workspace *crd.Workspace, claim string) {
	if claim == "" || !workspace.IsEnabled() {
		return
	}
	readOnly := workspace.GetReadOnly()
	podSpec.Volumes = []corev1.Volume{
		{
			Name: workspaceVolumeName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: claim,
					ReadOnly:  readOnly,
				},
			},
		},
	}
	podSpec.Containers[0].VolumeMounts = []corev1.VolumeMount{
		{
			Name:      workspaceVolumeName,
			MountPath: workspace.GetMountPath(),
			ReadOnly:  readOnly,
			SubPath:   workspace.GetSubPath(),
		},
	}
}

// buildEnv converts validated tool arguments (with CRD defaults applied) into
// container environment variables.
func buildEnv(spec *crd.BuraRunTaskSpec, arguments map[string]any) ([]corev1.EnvVar, error) {
	var env []corev1.EnvVar
	seen := make(map[string]string, len(spec.Parameters))
	for _, p := range spec.Parameters {
		if !envVarNameRegex.MatchString(p.EnvVar) {
			return nil, fmt.Errorf("parameter %q declares envVar %q which is not a safe environment variable name", p.Name, p.EnvVar)
		}
		if prev, dup := seen[p.EnvVar]; dup {
			return nil, fmt.Errorf("parameters %q and %q both inject envVar %q", prev, p.Name, p.EnvVar)
		}
		seen[p.EnvVar] = p.Name

		var value any
		var present bool
		if arguments != nil {
			value, present = arguments[p.Name]
		}
		if !present {
			switch {
			case p.IsRequired():
				return nil, fmt.Errorf("missing required argument %q", p.Name)
			case p.Default != nil:
				decoded, err := decodeDefault(&p)
				if err != nil {
					return nil, fmt.Errorf("parameter %q: %w", p.Name, err)
				}
				value, present = decoded, true
			}
		}
		if !present {
			// Optional parameter with no value and no default: not injected.
			continue
		}
		encoded, err := encodeEnvValue(p.Type, value)
		if err != nil {
			return nil, fmt.Errorf("parameter %q: %w", p.Name, err)
		}
		if strings.ContainsRune(encoded, 0) {
			return nil, fmt.Errorf("parameter %q: value contains a NUL byte", p.Name)
		}
		env = append(env, corev1.EnvVar{Name: p.EnvVar, Value: encoded})
	}
	return env, nil
}

// decodeDefault parses a CRD string default into the value matching the
// parameter's declared type.
func decodeDefault(p *crd.Parameter) (any, error) {
	switch p.Type {
	case crd.ParameterTypeString:
		return *p.Default, nil
	case crd.ParameterTypeInteger:
		n, err := strconv.ParseInt(strings.TrimSpace(*p.Default), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("default %q is not a valid integer", *p.Default)
		}
		return n, nil
	case crd.ParameterTypeBoolean:
		b, err := strconv.ParseBool(strings.TrimSpace(*p.Default))
		if err != nil {
			return nil, fmt.Errorf("default %q is not a valid boolean", *p.Default)
		}
		return b, nil
	default:
		return nil, fmt.Errorf("unsupported parameter type %q", p.Type)
	}
}

// encodeEnvValue converts an argument value of the declared parameter type
// into the string stored in the container environment.
func encodeEnvValue(paramType string, value any) (string, error) {
	switch paramType {
	case crd.ParameterTypeString:
		s, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("expected a string value, got %T", value)
		}
		return s, nil
	case crd.ParameterTypeInteger:
		switch n := value.(type) {
		case float64:
			if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
				return "", fmt.Errorf("expected an integer value, got %v", n)
			}
			return strconv.FormatInt(int64(n), 10), nil
		case int:
			return strconv.Itoa(n), nil
		case int32:
			return strconv.FormatInt(int64(n), 10), nil
		case int64:
			return strconv.FormatInt(n, 10), nil
		case string:
			parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
			if err != nil {
				return "", fmt.Errorf("expected an integer value, got %q", n)
			}
			return strconv.FormatInt(parsed, 10), nil
		default:
			return "", fmt.Errorf("expected an integer value, got %T", value)
		}
	case crd.ParameterTypeBoolean:
		switch b := value.(type) {
		case bool:
			return strconv.FormatBool(b), nil
		case string:
			parsed, err := strconv.ParseBool(strings.TrimSpace(b))
			if err != nil {
				return "", fmt.Errorf("expected a boolean value, got %q", b)
			}
			return strconv.FormatBool(parsed), nil
		default:
			return "", fmt.Errorf("expected a boolean value, got %T", value)
		}
	default:
		return "", fmt.Errorf("unsupported parameter type %q", paramType)
	}
}

// jobNamePrefixFor renders a DNS-safe generateName prefix from the MCP tool
// name. Tool names may contain characters (such as '_') that are invalid in
// Kubernetes object names, so they are mapped to '-'.
func jobNamePrefixFor(toolName string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(toolName) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if len(name) > maxJobNameToolChars {
		name = strings.Trim(name[:maxJobNameToolChars], "-")
	}
	if name == "" {
		name = "run"
	}
	return jobNamePrefix + name + "-"
}

// labelValue renders a value safe for the bura.io/task label. Kubernetes
// label values are limited to 63 characters; BuraRunTask names are DNS-1123
// subdomains (ASCII), so byte truncation is rune-safe.
func labelValue(name string) string {
	if len(name) > 63 {
		return name[:63]
	}
	return name
}

// podSelectorFor renders the label selector used to find the pods and jobs
// spawned for a BuraRunTask.
func podSelectorFor(taskName string) string {
	return fmt.Sprintf("%s=%s,%s=%s", LabelTask, labelValue(taskName), LabelManagedBy, ManagedByValue)
}
