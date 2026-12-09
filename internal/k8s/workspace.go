package k8s

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	// MaxDNSSubdomainLength is the maximum length of a DNS-1123 subdomain,
	// which is the naming rule for PersistentVolumeClaim names.
	MaxDNSSubdomainLength = 253
	// MaxDNSLabelLength is the maximum length of a DNS-1123 label, which is
	// the naming rule for namespace names.
	MaxDNSLabelLength = 63
)

var (
	// dns1123SubdomainRegex is the strict DNS-1123 subdomain rule:
	// lowercase alphanumeric characters or '-', start and end with an
	// alphanumeric character, dots allowed as separators.
	dns1123SubdomainRegex = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

	// dns1123LabelRegex is the DNS-1123 label rule (no dots), used for
	// namespace names.
	dns1123LabelRegex = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

// ValidateClaimName verifies that name is usable as a PersistentVolumeClaim
// name: a non-empty DNS-1123 subdomain of at most 253 characters.
func ValidateClaimName(name string) error {
	if name == "" {
		return errors.New("workspace claim name must not be empty")
	}
	if len(name) > MaxDNSSubdomainLength {
		return fmt.Errorf("workspace claim name %q exceeds %d characters", name, MaxDNSSubdomainLength)
	}
	if !dns1123SubdomainRegex.MatchString(name) {
		return fmt.Errorf("workspace claim name %q is not a valid DNS-1123 subdomain: use only lowercase alphanumeric characters, '-' and '.', starting and ending with an alphanumeric character", name)
	}
	return nil
}

// ValidateNamespaceName verifies that name is usable as a Kubernetes
// namespace: a DNS-1123 label of at most 63 characters.
func ValidateNamespaceName(name string) error {
	if name == "" {
		return errors.New("namespace must not be empty")
	}
	if len(name) > MaxDNSLabelLength {
		return fmt.Errorf("namespace %q exceeds %d characters", name, MaxDNSLabelLength)
	}
	if !dns1123LabelRegex.MatchString(name) {
		return fmt.Errorf("namespace %q is not a valid DNS-1123 label", name)
	}
	return nil
}

// EnsureClaimExists verifies that the caller's workspace PVC exists in
// namespace before a Job that would mount it is scheduled. Kubernetes cannot
// mount a PersistentVolumeClaim across namespaces, so namespace must be the
// execution namespace the Job runs in.
func EnsureClaimExists(ctx context.Context, kube kubernetes.Interface, namespace, claim string) error {
	if err := ValidateClaimName(claim); err != nil {
		return err
	}
	_, err := kube.CoreV1().PersistentVolumeClaims(namespace).Get(ctx, claim, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("workspace claim %q not found in namespace %q: the calling agent must own a PersistentVolumeClaim with this name before the task can be scheduled", claim, namespace)
		}
		return fmt.Errorf("look up workspace claim %q in namespace %q: %w", claim, namespace, err)
	}
	return nil
}
