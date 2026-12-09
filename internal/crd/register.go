// Package crd contains the Go types for the bura.io/v1alpha1 BuraRunTask
// custom resource together with the runtime.Scheme registration required by
// client-go.
package crd

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// Group is the API group served for BuraRunTask resources.
	Group = "bura.io"
	// Version is the API version served for BuraRunTask resources.
	Version = "v1alpha1"
	// Kind is the Kubernetes kind of the custom resource.
	Kind = "BuraRunTask"
	// ListKind is the Kubernetes kind of the custom resource collection.
	ListKind = "BuraRunTaskList"
	// Plural is the plural resource name used in the API.
	Plural = "buraruntasks"
	// Singular is the singular resource name used in the API.
	Singular = "buraruntask"
	// ShortName is the kubectl short name of the resource.
	ShortName = "brt"
)

var (
	// SchemeGroupVersion is the group/version these types belong to.
	SchemeGroupVersion = schema.GroupVersion{Group: Group, Version: Version}

	// BuraRunTaskResource is the group/version/resource triple used to reach
	// BuraRunTask objects through the dynamic client.
	BuraRunTaskResource = SchemeGroupVersion.WithResource(Plural)

	// SchemeBuilder collects the functions needed to register these types
	// with a runtime.Scheme.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)

	// AddToScheme registers the BuraRunTask types with the given scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(SchemeGroupVersion,
		&BuraRunTask{},
		&BuraRunTaskList{},
	)
	// Register the group/version so list kinds and metav1 helpers resolve.
	metav1.AddToGroupVersion(scheme, SchemeGroupVersion)
	return nil
}
