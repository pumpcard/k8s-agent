package collector

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func newLimitRange(namespace, name string) *corev1.LimitRange {
	return &corev1.LimitRange{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{
			Type:           corev1.LimitTypeContainer,
			Max:            corev1.ResourceList{corev1.ResourceCPU: quantity("2"), corev1.ResourceMemory: quantity("2Gi")},
			Default:        corev1.ResourceList{corev1.ResourceCPU: quantity("500m"), corev1.ResourceMemory: quantity("256Mi")},
			DefaultRequest: corev1.ResourceList{corev1.ResourceCPU: quantity("100m"), corev1.ResourceMemory: quantity("128Mi")},
			// Min and MaxLimitRequestRatio left unset on purpose: empty maps must be omitted.
		}}},
	}
}

func newResourceQuota(namespace, name string) *corev1.ResourceQuota {
	return &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{corev1.ResourceRequestsCPU: quantity("10"), corev1.ResourcePods: quantity("20")}},
		Status:     corev1.ResourceQuotaStatus{Used: corev1.ResourceList{corev1.ResourceRequestsCPU: quantity("2"), corev1.ResourcePods: quantity("3")}},
	}
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}

func TestCollectLimits_IncludesKubeSystem(t *testing.T) {
	ctx := context.Background()
	client := k8sfake.NewSimpleClientset(
		newLimitRange("payments", "limits"), newLimitRange(metav1.NamespaceSystem, "limits"),
		newResourceQuota("payments", "quota"), newResourceQuota(metav1.NamespaceSystem, "quota"),
	)

	complete, limitRanges := CollectLimitRanges(ctx, client)
	if !complete {
		t.Fatal("limit ranges incomplete")
	}
	gotLimits := map[string]string{}
	for _, lr := range limitRanges {
		gotLimits[lr.Namespace] = toJSON(t, lr)
	}
	wantPaymentsLimit := `{"namespace":"payments","name":"limits","limits":[{"type":"Container",` +
		`"max":{"cpu":"2","memory":"2Gi"},"default":{"cpu":"500m","memory":"256Mi"},` +
		`"default_request":{"cpu":"100m","memory":"128Mi"}}]}`
	if gotLimits["payments"] != wantPaymentsLimit {
		t.Errorf("payments limit range\n got %s\nwant %s", gotLimits["payments"], wantPaymentsLimit)
	}
	if _, ok := gotLimits[metav1.NamespaceSystem]; !ok {
		t.Errorf("limit ranges = %s, want kube-system included", toJSON(t, limitRanges))
	}

	complete, quotas := CollectResourceQuotas(ctx, client)
	if !complete {
		t.Fatal("resource quotas incomplete")
	}
	gotQuotas := map[string]string{}
	for _, rq := range quotas {
		gotQuotas[rq.Namespace] = toJSON(t, rq)
	}
	wantPaymentsQuota := `{"namespace":"payments","name":"quota","hard":{"pods":"20","requests.cpu":"10"},"used":{"pods":"3","requests.cpu":"2"}}`
	if gotQuotas["payments"] != wantPaymentsQuota {
		t.Errorf("payments quota\n got %s\nwant %s", gotQuotas["payments"], wantPaymentsQuota)
	}
	if _, ok := gotQuotas[metav1.NamespaceSystem]; !ok {
		t.Errorf("resource quotas = %s, want kube-system included", toJSON(t, quotas))
	}
}

func TestCollectResourceQuotas_UsesEnforcedHardAndScopes(t *testing.T) {
	ctx := context.Background()
	quota := newResourceQuota("payments", "quota")
	quota.Spec.Hard = corev1.ResourceList{corev1.ResourceRequestsCPU: quantity("8")}
	quota.Status.Hard = corev1.ResourceList{corev1.ResourceRequestsCPU: quantity("4")}
	quota.Spec.Scopes = []corev1.ResourceQuotaScope{corev1.ResourceQuotaScopeNotBestEffort}
	quota.Spec.ScopeSelector = &corev1.ScopeSelector{
		MatchExpressions: []corev1.ScopedResourceSelectorRequirement{{
			ScopeName: corev1.ResourceQuotaScopePriorityClass,
			Operator:  corev1.ScopeSelectorOpIn,
			Values:    []string{"high"},
		}},
	}
	client := k8sfake.NewSimpleClientset(quota)

	complete, quotas := CollectResourceQuotas(ctx, client)
	if !complete {
		t.Fatal("resource quotas incomplete")
	}
	want := `[{"namespace":"payments","name":"quota","hard":{"requests.cpu":"4"},"used":{"pods":"3","requests.cpu":"2"},` +
		`"scopes":["NotBestEffort"],"scope_selector":{"match_expressions":[{"scope_name":"PriorityClass","operator":"In","values":["high"]}]}}]`
	if got := toJSON(t, quotas); got != want {
		t.Errorf("resource_quotas JSON\n got %s\nwant %s", got, want)
	}
}

func TestCollectLimits_EmptyCluster(t *testing.T) {
	ctx := context.Background()
	client := k8sfake.NewSimpleClientset()
	complete, limitRanges := CollectLimitRanges(ctx, client)
	if !complete {
		t.Fatal("limit ranges incomplete")
	}
	if got := toJSON(t, limitRanges); got != "[]" {
		t.Errorf("limit_ranges JSON = %s, want []", got)
	}
	complete, quotas := CollectResourceQuotas(ctx, client)
	if !complete {
		t.Fatal("resource quotas incomplete")
	}
	if got := toJSON(t, quotas); got != "[]" {
		t.Errorf("resource_quotas JSON = %s, want []", got)
	}
}

func TestCollectLimits_ListFailureIsIncomplete(t *testing.T) {
	ctx := context.Background()
	client := k8sfake.NewSimpleClientset(newLimitRange("payments", "limits"), newResourceQuota("payments", "quota"))
	forbidden := func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden: cannot list resource")
	}
	client.PrependReactor("list", "limitranges", forbidden)
	client.PrependReactor("list", "resourcequotas", forbidden)

	complete, limitRanges := CollectLimitRanges(ctx, client)
	if complete {
		t.Fatal("limit ranges reported complete on list failure")
	}
	if got := toJSON(t, limitRanges); got != "[]" {
		t.Errorf("limit_ranges JSON on list failure = %s, want []", got)
	}
	complete, quotas := CollectResourceQuotas(ctx, client)
	if complete {
		t.Fatal("resource quotas reported complete on list failure")
	}
	if got := toJSON(t, quotas); got != "[]" {
		t.Errorf("resource_quotas JSON on list failure = %s, want []", got)
	}
}
