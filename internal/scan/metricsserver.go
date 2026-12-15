package scan

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
)

// usageFromMetricsServer sets the usage of the containers to the current
// usage of metrics-server.
func usageFromMetricsServer(ctx context.Context, inv *inventory, metrics metricsclient.Interface, namespaces []string) error {
	if len(namespaces) == 0 {
		namespaces = []string{metav1.NamespaceAll}
	}

	var samplesCPU, samplesMem []sample

	for _, ns := range namespaces {
		list, err := metrics.MetricsV1beta1().PodMetricses(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return fmt.Errorf("metrics-server: %w", err)
		}

		for i := range list.Items {
			pm := &list.Items[i]
			for _, c := range pm.Containers {
				s := sample{namespace: pm.Namespace, pod: pm.Name, container: c.Name}
				if q, ok := c.Usage[corev1.ResourceCPU]; ok {
					s.value = float64(q.MilliValue())
					samplesCPU = append(samplesCPU, s)
				}

				if q, ok := c.Usage[corev1.ResourceMemory]; ok {
					s.value = float64(q.Value())
					samplesMem = append(samplesMem, s)
				}
			}
		}
	}
	// Only running pods: no name matching.
	inv.apply(samplesCPU, nil, func(r *Resources, v float64) { r.CPU = max(r.CPU, int64(v)) })
	inv.apply(samplesMem, nil, func(r *Resources, v float64) { r.Memory = max(r.Memory, int64(v)) })

	return nil
}
