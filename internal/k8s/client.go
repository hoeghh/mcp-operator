// Package k8s contains the Kubernetes client wiring, workspace-claim helpers
// and the BuraRunTask registry used by bura-mcp.
package k8s

import (
	"fmt"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// DefaultQPS and DefaultBurst tune the client-go rate limiter for a server
// that keeps a long-lived watch plus one Job/Pod watch per in-flight task.
const (
	DefaultQPS   = 20.0
	DefaultBurst = 50
)

// Clients bundles the Kubernetes clients used by bura-mcp.
type Clients struct {
	// Kube is the typed clientset for core Kubernetes objects (Jobs, Pods,
	// PersistentVolumeClaims).
	Kube kubernetes.Interface

	// Dynamic talks to the bura.io API group (BuraRunTask custom resources).
	Dynamic dynamic.Interface

	// REST is the underlying REST configuration.
	REST *rest.Config
}

// NewClients builds Kubernetes clients from in-cluster configuration, falling
// back to the standard kubeconfig loading rules for local development.
func NewClients() (*Clients, error) {
	restConfig, err := loadRESTConfig()
	if err != nil {
		return nil, err
	}
	restConfig.QPS = DefaultQPS
	restConfig.Burst = DefaultBurst
	restConfig.UserAgent = "bura-mcp"

	kube, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes clientset: %w", err)
	}
	dyn, err := dynamic.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client: %w", err)
	}
	return &Clients{Kube: kube, Dynamic: dyn, REST: restConfig}, nil
}

func loadRESTConfig() (*rest.Config, error) {
	if cfg, err := rest.InClusterConfig(); err == nil {
		return cfg, nil
	}
	// Not running inside a pod (local development): fall back to the standard
	// kubeconfig loading rules.
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	overrides := &clientcmd.ConfigOverrides{}
	kubeConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides)
	cfg, err := kubeConfig.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load in-cluster or kubeconfig configuration: %w", err)
	}
	return cfg, nil
}
