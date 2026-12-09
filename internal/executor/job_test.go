package executor

import (
	"strings"
	"testing"

	"github.com/bura-io/bura-mcp/internal/crd"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func helmLintTask() *crd.BuraRunTask {
	required := true
	return &crd.BuraRunTask{
		ObjectMeta: metav1.ObjectMeta{Name: "helm-lint", Namespace: "agents"},
		Spec: crd.BuraRunTaskSpec{
			ToolName:    "helm_lint",
			Description: "Lint a Helm chart in the agent workspace",
			Workspace: &crd.Workspace{
				Enabled:   boolPtrTrue(),
				MountPath: strPtr("/workspace"),
				ReadOnly:  boolPtrTrue(),
			},
			Parameters: []crd.Parameter{
				{Name: "chart_path", Type: crd.ParameterTypeString, Description: "chart path", Required: &required, EnvVar: "CHART_PATH"},
				{Name: "strict", Type: crd.ParameterTypeBoolean, Description: "strict mode", Default: strPtr("false"), EnvVar: "STRICT"},
				{Name: "retries", Type: crd.ParameterTypeInteger, Description: "retries", Default: strPtr("3"), EnvVar: "RETRIES"},
			},
			Runner: crd.Runner{
				Image:              "alpine/helm:3.16.1",
				Command:            []string{"/bin/sh", "-c"},
				Args:               []string{`helm lint "${CHART_PATH}"`},
				ServiceAccountName: "bura-runner",
				SecurityContext: &crd.RunnerSecurityContext{
					RunAsUser: int64Ptr(65532),
					FSGroup:   int64Ptr(65532),
				},
				Resources: &corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")},
				},
			},
		},
	}
}

func TestBuildJobFull(t *testing.T) {
	task := helmLintTask()
	args := map[string]any{"chart_path": "/workspace/chart"}

	job, err := buildJob(task, args, "workspace-agent-1", "exec")
	if err != nil {
		t.Fatalf("buildJob: %v", err)
	}

	// Identity and generation.
	if job.GenerateName != "bura-task-helm-lint-" {
		t.Errorf("GenerateName = %q, want %q", job.GenerateName, "bura-task-helm-lint-")
	}
	if job.Namespace != "exec" {
		t.Errorf("Namespace = %q, want exec", job.Namespace)
	}
	if job.Labels[LabelTask] != "helm-lint" || job.Labels[LabelManagedBy] != ManagedByValue {
		t.Errorf("job labels = %v", job.Labels)
	}

	// Job spec safety knobs.
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 {
		t.Errorf("BackoffLimit = %v, want 0", job.Spec.BackoffLimit)
	}
	if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != 300 {
		t.Errorf("ActiveDeadlineSeconds = %v, want 300 (default)", job.Spec.ActiveDeadlineSeconds)
	}
	if job.Spec.TTLSecondsAfterFinished == nil || *job.Spec.TTLSecondsAfterFinished != 60 {
		t.Errorf("TTLSecondsAfterFinished = %v, want 60 (default)", job.Spec.TTLSecondsAfterFinished)
	}

	pod := job.Spec.Template
	if len(pod.Spec.Containers) != 1 {
		t.Fatalf("containers = %d, want 1", len(pod.Spec.Containers))
	}
	c := pod.Spec.Containers[0]
	if c.Name != ContainerName {
		t.Errorf("container name = %q, want %q", c.Name, ContainerName)
	}
	if c.Image != "alpine/helm:3.16.1" {
		t.Errorf("image = %q", c.Image)
	}
	if strings.Join(c.Command, " ") != "/bin/sh -c" {
		t.Errorf("command = %v", c.Command)
	}
	if len(c.Args) != 1 || c.Args[0] != `helm lint "${CHART_PATH}"` {
		t.Errorf("args = %v", c.Args)
	}
	if pod.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("RestartPolicy = %q, want Never", pod.Spec.RestartPolicy)
	}
	if pod.Spec.ServiceAccountName != "bura-runner" {
		t.Errorf("ServiceAccountName = %q", pod.Spec.ServiceAccountName)
	}
	if pod.Labels[LabelTask] != "helm-lint" || pod.Labels[LabelManagedBy] != ManagedByValue {
		t.Errorf("pod template labels = %v", pod.Labels)
	}

	// Environment: provided argument, boolean default, integer default.
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	if env["CHART_PATH"] != "/workspace/chart" {
		t.Errorf("CHART_PATH = %q, want /workspace/chart", env["CHART_PATH"])
	}
	if env["STRICT"] != "false" {
		t.Errorf("STRICT = %q, want false (default)", env["STRICT"])
	}
	if env["RETRIES"] != "3" {
		t.Errorf("RETRIES = %q, want 3 (default)", env["RETRIES"])
	}
	if len(c.Env) != 3 {
		t.Errorf("env has %d entries, want 3: %v", len(c.Env), c.Env)
	}

	// Workspace PVC mount.
	if len(pod.Spec.Volumes) != 1 {
		t.Fatalf("volumes = %d, want 1", len(pod.Spec.Volumes))
	}
	pvcVol := pod.Spec.Volumes[0].PersistentVolumeClaim
	if pvcVol == nil {
		t.Fatal("volume is not a PersistentVolumeClaimVolumeSource")
	}
	if pvcVol.ClaimName != "workspace-agent-1" {
		t.Errorf("claim = %q, want workspace-agent-1", pvcVol.ClaimName)
	}
	if !pvcVol.ReadOnly {
		t.Error("volume readOnly = false, want true")
	}
	if len(c.VolumeMounts) != 1 {
		t.Fatalf("volumeMounts = %d, want 1", len(c.VolumeMounts))
	}
	mount := c.VolumeMounts[0]
	if mount.MountPath != "/workspace" || mount.SubPath != "" {
		t.Errorf("mount = %+v, want /workspace with no subPath", mount)
	}
	if !mount.ReadOnly {
		t.Error("mount readOnly = false, want true")
	}

	// Security contexts.
	if pod.Spec.SecurityContext == nil {
		t.Fatal("pod securityContext is nil")
	}
	if pod.Spec.SecurityContext.RunAsNonRoot == nil || !*pod.Spec.SecurityContext.RunAsNonRoot {
		t.Error("pod runAsNonRoot not enforced")
	}
	if pod.Spec.SecurityContext.FSGroup == nil || *pod.Spec.SecurityContext.FSGroup != 65532 {
		t.Errorf("pod fsGroup = %v, want 65532", pod.Spec.SecurityContext.FSGroup)
	}
	if c.SecurityContext == nil || c.SecurityContext.RunAsUser == nil || *c.SecurityContext.RunAsUser != 65532 {
		t.Errorf("container runAsUser = %+v, want 65532", c.SecurityContext)
	}

	// Resources.
	if c.Resources.Requests.Memory().String() != "256Mi" {
		t.Errorf("requests.memory = %v, want 256Mi", c.Resources.Requests.Memory())
	}
	if c.Resources.Limits.Cpu().String() != "500m" {
		t.Errorf("limits.cpu = %v, want 500m", c.Resources.Limits.Cpu())
	}
}

func TestBuildJobWorkspaceDisabled(t *testing.T) {
	task := helmLintTask()
	enabled := false
	task.Spec.Workspace.Enabled = &enabled

	job, err := buildJob(task, map[string]any{"chart_path": "/workspace/chart"}, "", "exec")
	if err != nil {
		t.Fatalf("buildJob with workspace disabled: %v", err)
	}
	c := job.Spec.Template.Spec.Containers[0]
	if len(job.Spec.Template.Spec.Volumes) != 0 {
		t.Errorf("volumes = %d, want 0 when workspace disabled", len(job.Spec.Template.Spec.Volumes))
	}
	if len(c.VolumeMounts) != 0 {
		t.Errorf("volumeMounts = %d, want 0 when workspace disabled", len(c.VolumeMounts))
	}
}

func TestBuildJobWorkspaceSubPathAndWritable(t *testing.T) {
	task := helmLintTask()
	readOnly := false
	task.Spec.Workspace.ReadOnly = &readOnly
	task.Spec.Workspace.SubPath = strPtr("charts")

	job, err := buildJob(task, map[string]any{"chart_path": "chart"}, "workspace-agent-1", "exec")
	if err != nil {
		t.Fatalf("buildJob: %v", err)
	}
	c := job.Spec.Template.Spec.Containers[0]
	mount := c.VolumeMounts[0]
	if mount.SubPath != "charts" {
		t.Errorf("mount subPath = %q, want charts", mount.SubPath)
	}
	if mount.ReadOnly {
		t.Error("mount readOnly = true, want false")
	}
	pvcVol := job.Spec.Template.Spec.Volumes[0].PersistentVolumeClaim
	if pvcVol.ReadOnly {
		t.Error("volume readOnly = true, want false")
	}
}

func TestBuildJobErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*crd.BuraRunTask)
		args   map[string]any
		claim  string
		want   string
	}{
		{
			name:  "missing required argument",
			args:  map[string]any{},
			claim: "workspace-agent-1",
			want:  "missing required argument",
		},
		{
			name:  "invalid claim name",
			args:  map[string]any{"chart_path": "/workspace/chart"},
			claim: "Workspace_Agent",
			want:  "not a valid DNS-1123 subdomain",
		},
		{
			name:  "empty claim when workspace enabled",
			args:  map[string]any{"chart_path": "/workspace/chart"},
			claim: "",
			want:  "no valid workspace claim",
		},
		{
			name: "invalid env var name",
			mutate: func(task *crd.BuraRunTask) {
				task.Spec.Parameters[0].EnvVar = "9bad"
			},
			args:  map[string]any{"chart_path": "/workspace/chart"},
			claim: "workspace-agent-1",
			// Spec.Validate runs first and rejects the name with the same
			// identifier regex buildEnv enforces as defense in depth.
			want: `envVar "9bad" is invalid`,
		},
		{
			name: "duplicate env var",
			mutate: func(task *crd.BuraRunTask) {
				task.Spec.Parameters[1].EnvVar = "CHART_PATH"
			},
			args:  map[string]any{"chart_path": "/workspace/chart"},
			claim: "workspace-agent-1",
			want:  "both inject envVar",
		},
		{
			name:  "wrong argument type",
			args:  map[string]any{"chart_path": 42},
			claim: "workspace-agent-1",
			want:  "expected a string value",
		},
		{
			name:  "non-integer value for integer parameter",
			args:  map[string]any{"chart_path": "/workspace/chart", "retries": 1.5},
			claim: "workspace-agent-1",
			want:  "expected an integer value",
		},
		{
			name: "unparseable integer default",
			mutate: func(task *crd.BuraRunTask) {
				task.Spec.Parameters[2].Default = strPtr("many")
			},
			args:  map[string]any{"chart_path": "/workspace/chart"},
			claim: "workspace-agent-1",
			want:  "not a valid integer",
		},
		{
			name: "invalid spec",
			mutate: func(task *crd.BuraRunTask) {
				task.Spec.ToolName = "helm.lint"
			},
			args:  map[string]any{"chart_path": "/workspace/chart"},
			claim: "workspace-agent-1",
			want:  "invalid BuraRunTask",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := helmLintTask()
			if tc.mutate != nil {
				tc.mutate(task)
			}
			_, err := buildJob(task, tc.args, tc.claim, "exec")
			if err == nil {
				t.Fatal("buildJob = nil error, want error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestBuildJobJobNameSanitization(t *testing.T) {
	// toolName is validated up front (1-64 chars of [a-zA-Z0-9_-]), so the
	// sanitizer only has to cope with uppercase and underscores.
	task := helmLintTask()
	task.Spec.ToolName = "Weird_Tool-Name"
	job, err := buildJob(task, map[string]any{"chart_path": "x"}, "workspace-agent-1", "exec")
	if err != nil {
		t.Fatalf("buildJob: %v", err)
	}
	if job.GenerateName != "bura-task-weird-tool-name-" {
		t.Errorf("GenerateName = %q, want %q", job.GenerateName, "bura-task-weird-tool-name-")
	}

	// The longest valid tool names are bounded in the generated job name.
	task.Spec.ToolName = strings.Repeat("a", 64)
	job, err = buildJob(task, map[string]any{"chart_path": "x"}, "workspace-agent-1", "exec")
	if err != nil {
		t.Fatalf("buildJob: %v", err)
	}
	want := "bura-task-" + strings.Repeat("a", maxJobNameToolChars) + "-"
	if job.GenerateName != want {
		t.Errorf("GenerateName = %q (%d chars), want %q", job.GenerateName, len(job.GenerateName), want)
	}
}

func TestLabelValueTruncation(t *testing.T) {
	long := strings.Repeat("n", 100)
	if got := labelValue(long); len(got) != 63 {
		t.Errorf("labelValue(long) length = %d, want 63", len(got))
	}
	if got := labelValue("short"); got != "short" {
		t.Errorf("labelValue(short) = %q, want short", got)
	}
}

func TestPodSelectorFor(t *testing.T) {
	sel := podSelectorFor("helm-lint")
	want := "bura.io/task=helm-lint,bura.io/managed-by=bura-mcp"
	if sel != want {
		t.Errorf("podSelectorFor = %q, want %q", sel, want)
	}
}

func TestEncodeEnvValueIntegerForms(t *testing.T) {
	cases := []struct {
		value any
		want  string
	}{
		{float64(300), "300"},
		{int(7), "7"},
		{int32(8), "8"},
		{int64(9), "9"},
		{"10", "10"},
	}
	for _, tc := range cases {
		got, err := encodeEnvValue(crd.ParameterTypeInteger, tc.value)
		if err != nil {
			t.Errorf("encodeEnvValue(%v) error: %v", tc.value, err)
			continue
		}
		if got != tc.want {
			t.Errorf("encodeEnvValue(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
	if _, err := encodeEnvValue(crd.ParameterTypeInteger, 1.5); err == nil {
		t.Error("encodeEnvValue(1.5) = nil error, want error")
	}
	if _, err := encodeEnvValue(crd.ParameterTypeBoolean, "maybe"); err == nil {
		t.Error("encodeEnvValue(boolean, \"maybe\") = nil error, want error")
	}
	got, err := encodeEnvValue(crd.ParameterTypeBoolean, "true")
	if err != nil || got != "true" {
		t.Errorf("encodeEnvValue(boolean, \"true\") = (%q, %v)", got, err)
	}
}

func TestEncodeEnvValueNULRejected(t *testing.T) {
	task := helmLintTask()
	args := map[string]any{"chart_path": "bad\x00value"}
	_, err := buildJob(task, args, "workspace-agent-1", "exec")
	if err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Errorf("buildJob with NUL byte = %v, want NUL error", err)
	}
}

func TestBuildJobNoSecurityContext(t *testing.T) {
	task := helmLintTask()
	task.Spec.Runner.SecurityContext = nil
	task.Spec.Runner.Resources = nil
	task.Spec.Runner.ServiceAccountName = ""

	job, err := buildJob(task, map[string]any{"chart_path": "x"}, "workspace-agent-1", "exec")
	if err != nil {
		t.Fatalf("buildJob: %v", err)
	}
	podSpec := job.Spec.Template.Spec
	if podSpec.SecurityContext != nil {
		t.Error("pod securityContext set without runner securityContext")
	}
	if podSpec.Containers[0].SecurityContext != nil {
		t.Error("container securityContext set without runner securityContext")
	}
	if podSpec.ServiceAccountName != "" {
		t.Error("serviceAccountName set without runner value")
	}
	if len(podSpec.Containers[0].Resources.Limits) != 0 || len(podSpec.Containers[0].Resources.Requests) != 0 {
		t.Error("resources set without runner value")
	}
}

func TestBuildJobTimeoutAndTTLOverrides(t *testing.T) {
	task := helmLintTask()
	task.Spec.TimeoutSeconds = int32Ptr(120)
	task.Spec.TTLSecondsAfterFinished = int32Ptr(30)

	job, err := buildJob(task, map[string]any{"chart_path": "x"}, "workspace-agent-1", "exec")
	if err != nil {
		t.Fatalf("buildJob: %v", err)
	}
	if *job.Spec.ActiveDeadlineSeconds != 120 {
		t.Errorf("ActiveDeadlineSeconds = %d, want 120", *job.Spec.ActiveDeadlineSeconds)
	}
	if *job.Spec.TTLSecondsAfterFinished != 30 {
		t.Errorf("TTLSecondsAfterFinished = %d, want 30", *job.Spec.TTLSecondsAfterFinished)
	}
}

func strPtr(s string) *string { return &s }
func boolPtrTrue() *bool      { b := true; return &b }
func int64Ptr(i int64) *int64 { return &i }
func int32Ptr(i int32) *int32 { return &i }
