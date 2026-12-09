package crd

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestSpecDefaults(t *testing.T) {
	spec := &BuraRunTaskSpec{}
	if got := spec.GetTimeoutSeconds(); got != DefaultTimeoutSeconds {
		t.Errorf("GetTimeoutSeconds() = %d, want %d", got, DefaultTimeoutSeconds)
	}
	if got := spec.GetTTLSecondsAfterFinished(); got != DefaultTTLSecondsAfterFinished {
		t.Errorf("GetTTLSecondsAfterFinished() = %d, want %d", got, DefaultTTLSecondsAfterFinished)
	}
	if got := spec.GetMaxOutputBytes(); got != DefaultMaxOutputBytes {
		t.Errorf("GetMaxOutputBytes() = %d, want %d", got, DefaultMaxOutputBytes)
	}

	// A nil workspace section defaults to enabled, read-only, /workspace.
	var ws *Workspace
	if !ws.IsEnabled() {
		t.Error("nil workspace IsEnabled() = false, want true")
	}
	if got := ws.GetMountPath(); got != DefaultWorkspaceMountPath {
		t.Errorf("nil workspace GetMountPath() = %q, want %q", got, DefaultWorkspaceMountPath)
	}
	if !ws.GetReadOnly() {
		t.Error("nil workspace GetReadOnly() = false, want true")
	}
	if got := ws.GetSubPath(); got != "" {
		t.Errorf("nil workspace GetSubPath() = %q, want empty", got)
	}

	// An empty workspace object gets the same defaults.
	empty := &Workspace{}
	if !empty.IsEnabled() || empty.GetMountPath() != DefaultWorkspaceMountPath || !empty.GetReadOnly() {
		t.Error("empty workspace did not receive defaults")
	}

	var param *Parameter
	if param.IsRequired() {
		t.Error("nil parameter IsRequired() = true, want false")
	}
	if (&Parameter{}).IsRequired() {
		t.Error("parameter without Required IsRequired() = true, want false")
	}
}

func TestSpecExplicitValues(t *testing.T) {
	timeout := int32(42)
	ttl := int32(0) // explicit zero must be honoured
	maxOut := int64(1024)
	enabled := false
	readOnly := false
	mountPath := "/data"
	subPath := "charts"
	spec := &BuraRunTaskSpec{
		TimeoutSeconds:          &timeout,
		TTLSecondsAfterFinished: &ttl,
		MaxOutputBytes:          &maxOut,
		Workspace: &Workspace{
			Enabled:   &enabled,
			MountPath: &mountPath,
			ReadOnly:  &readOnly,
			SubPath:   &subPath,
		},
	}
	if got := spec.GetTimeoutSeconds(); got != 42 {
		t.Errorf("GetTimeoutSeconds() = %d, want 42", got)
	}
	if got := spec.GetTTLSecondsAfterFinished(); got != 0 {
		t.Errorf("GetTTLSecondsAfterFinished() = %d, want 0", got)
	}
	if got := spec.GetMaxOutputBytes(); got != 1024 {
		t.Errorf("GetMaxOutputBytes() = %d, want 1024", got)
	}
	if spec.Workspace.IsEnabled() {
		t.Error("workspace IsEnabled() = true, want false")
	}
	if got := spec.Workspace.GetMountPath(); got != "/data" {
		t.Errorf("workspace GetMountPath() = %q, want /data", got)
	}
	if spec.Workspace.GetReadOnly() {
		t.Error("workspace GetReadOnly() = true, want false")
	}
	if got := spec.Workspace.GetSubPath(); got != "charts" {
		t.Errorf("workspace GetSubPath() = %q, want charts", got)
	}

	required := true
	if !(&Parameter{Required: &required}).IsRequired() {
		t.Error("parameter with Required=true IsRequired() = false, want true")
	}
}

func TestSpecValidate(t *testing.T) {
	valid := func() *BuraRunTaskSpec {
		return &BuraRunTaskSpec{
			ToolName:    "helm_lint",
			Description: "Lint a Helm chart",
			Runner:      Runner{Image: "alpine/helm:3.16.1"},
			Parameters: []Parameter{
				{Name: "chart_path", Type: ParameterTypeString, Description: "chart path", EnvVar: "CHART_PATH"},
			},
		}
	}
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*BuraRunTaskSpec)
	}{
		{"empty tool name", func(s *BuraRunTaskSpec) { s.ToolName = "" }},
		{"tool name with dot", func(s *BuraRunTaskSpec) { s.ToolName = "helm.lint" }},
		{"tool name too long", func(s *BuraRunTaskSpec) { s.ToolName = string(make([]byte, 65)) }},
		{"empty description", func(s *BuraRunTaskSpec) { s.Description = "   " }},
		{"empty image", func(s *BuraRunTaskSpec) { s.Runner.Image = "" }},
		{"bad parameter name", func(s *BuraRunTaskSpec) { s.Parameters[0].Name = "chart-path" }},
		{"bad parameter type", func(s *BuraRunTaskSpec) { s.Parameters[0].Type = "float" }},
		{"empty parameter description", func(s *BuraRunTaskSpec) { s.Parameters[0].Description = "" }},
		{"bad env var", func(s *BuraRunTaskSpec) { s.Parameters[0].EnvVar = "9LINT" }},
		{"duplicate parameter", func(s *BuraRunTaskSpec) {
			s.Parameters = append(s.Parameters, Parameter{Name: "chart_path", Type: ParameterTypeString, Description: "dup", EnvVar: "CHART_PATH_2"})
		}},
		{"duplicate env var", func(s *BuraRunTaskSpec) {
			s.Parameters = append(s.Parameters, Parameter{Name: "strict", Type: ParameterTypeBoolean, Description: "strict", EnvVar: "CHART_PATH"})
		}},
		{"relative mount path", func(s *BuraRunTaskSpec) {
			mountPath := "workspace"
			s.Workspace = &Workspace{MountPath: &mountPath}
		}},
		{"absolute sub path", func(s *BuraRunTaskSpec) {
			subPath := "/etc"
			s.Workspace = &Workspace{SubPath: &subPath}
		}},
		{"sub path traversal", func(s *BuraRunTaskSpec) {
			subPath := "../etc"
			s.Workspace = &Workspace{SubPath: &subPath}
		}},
		{"sub path not clean", func(s *BuraRunTaskSpec) {
			subPath := "charts/../secrets"
			s.Workspace = &Workspace{SubPath: &subPath}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := valid()
			tc.mutate(spec)
			if err := spec.Validate(); err == nil {
				t.Fatal("Validate() = nil, want error")
			}
		})
	}
}

func TestDeepCopyObject(t *testing.T) {
	runAsUser := int64(65532)
	fsGroup := int64(65532)
	quantity := resource.MustParse("256Mi")
	original := &BuraRunTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "helm-lint",
			Namespace:   "bura-system",
			Labels:      map[string]string{"app": "bura"},
			Annotations: map[string]string{"note": "original"},
		},
		Spec: BuraRunTaskSpec{
			ToolName:    "helm_lint",
			Description: "Lint a chart",
			Workspace: &Workspace{
				MountPath: strPtr("/workspace"),
				ReadOnly:  boolPtr(true),
			},
			Parameters: []Parameter{
				{Name: "chart_path", Type: ParameterTypeString, Description: "path", EnvVar: "CHART_PATH", Default: strPtr(".")},
			},
			Runner: Runner{
				Image:              "alpine/helm:3.16.1",
				Command:            []string{"sh", "-c"},
				Args:               []string{"helm lint"},
				ServiceAccountName: "bura-runner",
				SecurityContext: &RunnerSecurityContext{
					RunAsUser: &runAsUser,
					FSGroup:   &fsGroup,
				},
				Resources: &corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceMemory: quantity,
					},
				},
			},
		},
	}

	obj := original.DeepCopyObject()
	copied, ok := obj.(*BuraRunTask)
	if !ok {
		t.Fatalf("DeepCopyObject() returned %T, want *BuraRunTask", obj)
	}

	// Mutate the copy through every nested reference.
	copied.Labels["app"] = "changed"
	copied.Annotations["note"] = "changed"
	*copied.Spec.Workspace.MountPath = "/changed"
	*copied.Spec.Workspace.ReadOnly = false
	copied.Spec.Parameters[0].Default = strPtr("/changed")
	copied.Spec.Parameters[0].Name = "changed"
	copied.Spec.Runner.Command[0] = "changed"
	copied.Spec.Runner.Args[0] = "changed"
	*copied.Spec.Runner.SecurityContext.RunAsUser = 1
	*copied.Spec.Runner.SecurityContext.FSGroup = 1
	copied.Spec.Runner.Resources.Requests[corev1.ResourceMemory] = resource.MustParse("1Gi")
	copied.Spec.Runner.Image = "changed"

	// The original must be untouched.
	if original.Labels["app"] != "bura" {
		t.Error("original Labels mutated through copy")
	}
	if original.Annotations["note"] != "original" {
		t.Error("original Annotations mutated through copy")
	}
	if *original.Spec.Workspace.MountPath != "/workspace" {
		t.Error("original Workspace.MountPath mutated through copy")
	}
	if *original.Spec.Workspace.ReadOnly != true {
		t.Error("original Workspace.ReadOnly mutated through copy")
	}
	if *original.Spec.Parameters[0].Default != "." || original.Spec.Parameters[0].Name != "chart_path" {
		t.Error("original Parameters mutated through copy")
	}
	if original.Spec.Runner.Command[0] != "sh" || original.Spec.Runner.Args[0] != "helm lint" {
		t.Error("original Runner slices mutated through copy")
	}
	if *original.Spec.Runner.SecurityContext.RunAsUser != 65532 || *original.Spec.Runner.SecurityContext.FSGroup != 65532 {
		t.Error("original Runner.SecurityContext mutated through copy")
	}
	if got := original.Spec.Runner.Resources.Requests[corev1.ResourceMemory]; got.String() != "256Mi" {
		t.Errorf("original Runner.Resources mutated through copy: %v", got)
	}
	if original.Spec.Runner.Image != "alpine/helm:3.16.1" {
		t.Error("original Runner.Image mutated through copy")
	}

	// List deep copy.
	list := &BuraRunTaskList{Items: []BuraRunTask{*original}}
	listCopy := list.DeepCopy()
	listCopy.Items[0].Name = "changed"
	if list.Items[0].Name != "helm-lint" {
		t.Error("original list Items mutated through copy")
	}
	if _, ok := listCopy.DeepCopyObject().(*BuraRunTaskList); !ok {
		t.Error("BuraRunTaskList DeepCopyObject returned wrong type")
	}
}

func TestSchemeRegistration(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}

	gvks, _, err := scheme.ObjectKinds(&BuraRunTask{})
	if err != nil {
		t.Fatalf("ObjectKinds: %v", err)
	}
	if len(gvks) == 0 || gvks[0].Group != Group || gvks[0].Version != Version || gvks[0].Kind != Kind {
		t.Errorf("ObjectKinds = %v, want %s/%s Kind=%s", gvks, Group, Version, Kind)
	}

	obj, err := scheme.New(gvks[0])
	if err != nil {
		t.Fatalf("scheme.New: %v", err)
	}
	if _, ok := obj.(*BuraRunTask); !ok {
		t.Errorf("scheme.New returned %T, want *BuraRunTask", obj)
	}

	listGVKs, _, err := scheme.ObjectKinds(&BuraRunTaskList{})
	if err != nil {
		t.Fatalf("ObjectKinds(list): %v", err)
	}
	if len(listGVKs) == 0 || listGVKs[0].Kind != ListKind {
		t.Errorf("list ObjectKinds = %v, want Kind=%s", listGVKs, ListKind)
	}

	if BuraRunTaskResource.Group != Group || BuraRunTaskResource.Version != Version || BuraRunTaskResource.Resource != Plural {
		t.Errorf("BuraRunTaskResource = %v, want %s", BuraRunTaskResource, SchemeGroupVersion.WithResource(Plural))
	}
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }
