package controller

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// TestGetUnscheduledPodsSparesYoungPods documents a loop: the operator watches
// pods, so deleting a fresh unschedulable pod triggers a reconciliation that
// finds and deletes its replacement, until a node is available.
func TestGetUnscheduledPodsSparesYoungPods(t *testing.T) {
	labels := map[string]string{"app": "typesense"}
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "sts", Namespace: "ns"},
		Spec: appsv1.StatefulSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{TerminationGracePeriodSeconds: ptr.To[int64](90)},
			},
		},
	}

	pod := func(name string, age time.Duration, reason string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				Namespace:         "ns",
				Labels:            labels,
				CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				Conditions: []corev1.PodCondition{
					{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: reason},
				},
			},
		}
	}

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	r := &TypesenseClusterReconciler{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			pod("young", time.Minute, corev1.PodReasonUnschedulable),
			pod("stuck", 5*time.Minute, corev1.PodReasonUnschedulable),
			pod("gated", 5*time.Minute, corev1.PodReasonSchedulingGated),
		).Build(),
		logger: logr.Discard(),
	}

	pods, err := r.GetUnscheduledPods(context.Background(), sts)
	if err != nil {
		t.Fatal(err)
	}

	if len(pods) != 1 || pods[0].Name != "stuck" {
		names := make([]string, 0, len(pods))
		for _, p := range pods {
			names = append(names, p.Name)
		}
		t.Fatalf("expected only the stuck pod, got %v", names)
	}
}
