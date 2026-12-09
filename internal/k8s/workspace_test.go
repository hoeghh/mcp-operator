package k8s

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

func TestValidateClaimName(t *testing.T) {
	valid := []string{
		"a",
		"workspace-agent-1",
		"agent.workspace",
		"a-b-c",
		"0",
		strings.Repeat("a", MaxDNSSubdomainLength),
	}
	for _, name := range valid {
		if err := ValidateClaimName(name); err != nil {
			t.Errorf("ValidateClaimName(%q) = %v, want nil", name, err)
		}
	}

	invalid := []string{
		"",
		"Workspace",
		"workspace_agent",
		"-leading",
		"trailing-",
		"a..b",
		".hidden",
		"hidden.",
		"a b",
		"a/b",
		strings.Repeat("a", MaxDNSSubdomainLength+1),
	}
	for _, name := range invalid {
		if err := ValidateClaimName(name); err == nil {
			t.Errorf("ValidateClaimName(%q) = nil, want error", name)
		}
	}
}

func TestValidateNamespaceName(t *testing.T) {
	if err := ValidateNamespaceName("bura-agents"); err != nil {
		t.Errorf("ValidateNamespaceName(bura-agents) = %v, want nil", err)
	}
	for _, name := range []string{"", "Bura", "bura_agents", strings.Repeat("a", MaxDNSLabelLength+1)} {
		if err := ValidateNamespaceName(name); err == nil {
			t.Errorf("ValidateNamespaceName(%q) = nil, want error", name)
		}
	}
}

func TestEnsureClaimExists(t *testing.T) {
	ctx := context.Background()
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "workspace-agent-1", Namespace: "exec"},
	}
	kube := k8sfake.NewSimpleClientset(pvc)

	if err := EnsureClaimExists(ctx, kube, "exec", "workspace-agent-1"); err != nil {
		t.Errorf("EnsureClaimExists(existing) = %v, want nil", err)
	}

	err := EnsureClaimExists(ctx, kube, "exec", "workspace-agent-2")
	if err == nil {
		t.Fatal("EnsureClaimExists(missing) = nil, want error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error %q does not report not-found", err)
	}

	// Wrong namespace: the claim exists, but not where the Job would run.
	if err := EnsureClaimExists(ctx, kube, "other", "workspace-agent-1"); err == nil {
		t.Error("EnsureClaimExists(wrong namespace) = nil, want error")
	}

	// Invalid names are rejected before any API call.
	if err := EnsureClaimExists(ctx, kube, "exec", "BAD_NAME"); err == nil {
		t.Error("EnsureClaimExists(invalid name) = nil, want error")
	}
}
