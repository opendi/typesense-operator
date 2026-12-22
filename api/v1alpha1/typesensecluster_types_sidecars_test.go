package v1alpha1

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
)

// TestSidecarDefaultResourcesAreStable pins the sidecar defaults. They are part
// of the pod template hash, so changing them restarts every Typesense pod of
// every cluster that relies on them as soon as the operator is updated. Upstream
// lowered them in 0.5.0; this fork keeps the old values on purpose.
func TestSidecarDefaultResourcesAreStable(t *testing.T) {
	want := corev1.ResourceRequirements{
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("100m"),
			corev1.ResourceMemory: resource.MustParse("64Mi"),
		},
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("100m"),
			corev1.ResourceMemory: resource.MustParse("32Mi"),
		},
	}

	spec := &TypesenseClusterSpec{}
	for name, got := range map[string]corev1.ResourceRequirements{
		"metrics exporter": spec.GetMetricsExporterResources(),
		"healthcheck":      spec.GetHealthCheckSidecarResources(),
	} {
		if !apiequality.Semantic.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
}
