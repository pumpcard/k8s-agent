package collector

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// LimitRangeItem is one entry of a LimitRange spec. Quantities are Kubernetes quantity strings
// (resource.Quantity.String(), e.g. "500m", "128Mi"), keyed by resource name (e.g. "cpu").
type LimitRangeItem struct {
	Type                 string            `json:"type"` // Container | Pod | PersistentVolumeClaim
	Max                  map[string]string `json:"max,omitempty"`
	Min                  map[string]string `json:"min,omitempty"`
	Default              map[string]string `json:"default,omitempty"`
	DefaultRequest       map[string]string `json:"default_request,omitempty"`
	MaxLimitRequestRatio map[string]string `json:"max_limit_request_ratio,omitempty"`
}

type LimitRangeInfo struct {
	Namespace string           `json:"namespace"`
	Name      string           `json:"name"`
	Limits    []LimitRangeItem `json:"limits"`
}

// ResourceQuotaInfo carries spec.hard and status.used, keyed by resource name
// (e.g. "requests.cpu", "limits.memory", "pods") with quantity-string values.
type ResourceQuotaInfo struct {
	Namespace string            `json:"namespace"`
	Name      string            `json:"name"`
	Hard      map[string]string `json:"hard"`
	Used      map[string]string `json:"used"`
}

// CollectLimitRanges lists LimitRanges in every namespace except kube-system. A list failure
// (RBAC, API) is logged and yields an empty list so the snapshot still goes out.
func CollectLimitRanges(ctx context.Context, client kubernetes.Interface) []LimitRangeInfo {
	out := []LimitRangeInfo{}
	list, err := client.CoreV1().LimitRanges(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		collectorLog.Warn("limitranges_list_failed", "error", err)
		return out
	}
	for i := range list.Items {
		lr := &list.Items[i]
		if lr.Namespace == metav1.NamespaceSystem {
			continue
		}
		items := make([]LimitRangeItem, 0, len(lr.Spec.Limits))
		for _, limit := range lr.Spec.Limits {
			items = append(items, LimitRangeItem{
				Type:                 string(limit.Type),
				Max:                  resourceListToMap(limit.Max),
				Min:                  resourceListToMap(limit.Min),
				Default:              resourceListToMap(limit.Default),
				DefaultRequest:       resourceListToMap(limit.DefaultRequest),
				MaxLimitRequestRatio: resourceListToMap(limit.MaxLimitRequestRatio),
			})
		}
		out = append(out, LimitRangeInfo{Namespace: lr.Namespace, Name: lr.Name, Limits: items})
	}
	collectorLog.Info("limitranges_collected", "count", len(out))
	return out
}

// CollectResourceQuotas lists ResourceQuotas in every namespace except kube-system. A list
// failure (RBAC, API) is logged and yields an empty list so the snapshot still goes out.
func CollectResourceQuotas(ctx context.Context, client kubernetes.Interface) []ResourceQuotaInfo {
	out := []ResourceQuotaInfo{}
	list, err := client.CoreV1().ResourceQuotas(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		collectorLog.Warn("resourcequotas_list_failed", "error", err)
		return out
	}
	for i := range list.Items {
		rq := &list.Items[i]
		if rq.Namespace == metav1.NamespaceSystem {
			continue
		}
		out = append(out, ResourceQuotaInfo{
			Namespace: rq.Namespace,
			Name:      rq.Name,
			Hard:      resourceListToMap(rq.Spec.Hard),
			Used:      resourceListToMap(rq.Status.Used),
		})
	}
	collectorLog.Info("resourcequotas_collected", "count", len(out))
	return out
}

// resourceListToMap renders a ResourceList as resource name -> quantity string. The map is never
// nil, so a field without omitempty serializes as {} rather than null.
func resourceListToMap(list corev1.ResourceList) map[string]string {
	out := make(map[string]string, len(list))
	for name, quantity := range list {
		out[string(name)] = quantity.String()
	}
	return out
}
