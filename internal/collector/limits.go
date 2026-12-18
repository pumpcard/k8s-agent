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

// ResourceQuotaInfo carries the enforced quota ceiling and usage, keyed by resource
// name (e.g. "requests.cpu", "limits.memory", "pods") with quantity-string values.
// Hard is status.hard when the quota controller has written it, otherwise spec.hard.
// Scopes and ScopeSelector are omitted when the quota applies to every pod.
type ResourceQuotaInfo struct {
	Namespace     string                      `json:"namespace"`
	Name          string                      `json:"name"`
	Hard          map[string]string           `json:"hard"`
	Used          map[string]string           `json:"used"`
	Scopes        []string                    `json:"scopes,omitempty"`
	ScopeSelector *ResourceQuotaScopeSelector `json:"scope_selector,omitempty"`
}

type ResourceQuotaScopeSelector struct {
	MatchExpressions []ResourceQuotaScopeRequirement `json:"match_expressions,omitempty"`
}

type ResourceQuotaScopeRequirement struct {
	ScopeName string   `json:"scope_name"`
	Operator  string   `json:"operator"`
	Values    []string `json:"values,omitempty"`
}

// CollectLimitRanges lists LimitRanges in every namespace. A false bool means the
// read failed; the empty slice is not "no LimitRanges". The snapshot still goes out.
func CollectLimitRanges(ctx context.Context, client kubernetes.Interface) (bool, []LimitRangeInfo) {
	list, err := client.CoreV1().LimitRanges(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		collectorLog.Warn("limitranges_list_failed", "error", err)
		return false, []LimitRangeInfo{}
	}
	out := make([]LimitRangeInfo, 0, len(list.Items))
	for i := range list.Items {
		lr := &list.Items[i]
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
	return true, out
}

// CollectResourceQuotas lists ResourceQuotas in every namespace. A false bool means the
// read failed; the empty slice is not "no ResourceQuotas". The snapshot still goes out.
func CollectResourceQuotas(ctx context.Context, client kubernetes.Interface) (bool, []ResourceQuotaInfo) {
	list, err := client.CoreV1().ResourceQuotas(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		collectorLog.Warn("resourcequotas_list_failed", "error", err)
		return false, []ResourceQuotaInfo{}
	}
	out := make([]ResourceQuotaInfo, 0, len(list.Items))
	for i := range list.Items {
		rq := &list.Items[i]
		hard := rq.Status.Hard
		if len(hard) == 0 {
			hard = rq.Spec.Hard
		}
		out = append(out, ResourceQuotaInfo{
			Namespace:     rq.Namespace,
			Name:          rq.Name,
			Hard:          resourceListToMap(hard),
			Used:          resourceListToMap(rq.Status.Used),
			Scopes:        quotaScopes(rq.Spec.Scopes),
			ScopeSelector: quotaScopeSelector(rq.Spec.ScopeSelector),
		})
	}
	collectorLog.Info("resourcequotas_collected", "count", len(out))
	return true, out
}

func quotaScopes(scopes []corev1.ResourceQuotaScope) []string {
	if len(scopes) == 0 {
		return nil
	}
	out := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		out = append(out, string(scope))
	}
	return out
}

func quotaScopeSelector(selector *corev1.ScopeSelector) *ResourceQuotaScopeSelector {
	if selector == nil || len(selector.MatchExpressions) == 0 {
		return nil
	}
	out := &ResourceQuotaScopeSelector{
		MatchExpressions: make([]ResourceQuotaScopeRequirement, 0, len(selector.MatchExpressions)),
	}
	for _, expr := range selector.MatchExpressions {
		out.MatchExpressions = append(out.MatchExpressions, ResourceQuotaScopeRequirement{
			ScopeName: string(expr.ScopeName),
			Operator:  string(expr.Operator),
			Values:    expr.Values,
		})
	}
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
