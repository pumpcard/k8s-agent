package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func vpaObject(namespace, name string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "autoscaling.k8s.io/v1",
		"kind":       "VerticalPodAutoscaler",
		"metadata":   map[string]any{"namespace": namespace, "name": name},
		"spec":       spec,
	}}
}

func newVPAFakeClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{vpaGVR: "VerticalPodAutoscalerList"},
		objects...,
	)
}

func vpaDiscovery(groupVersions ...string) discovery.DiscoveryInterface {
	client := k8sfake.NewSimpleClientset()
	fd := client.Discovery().(*fakediscovery.FakeDiscovery)
	fd.Resources = []*metav1.APIResourceList{{
		GroupVersion: "v1",
		APIResources: []metav1.APIResource{{Name: "pods"}},
	}}
	for _, groupVersion := range groupVersions {
		fd.Resources = append(fd.Resources, &metav1.APIResourceList{
			GroupVersion: groupVersion,
			APIResources: []metav1.APIResource{{Name: "verticalpodautoscalers"}},
		})
	}
	return fd
}

type failingDiscovery struct {
	discovery.DiscoveryInterface
}

func (failingDiscovery) ServerGroups() (*metav1.APIGroupList, error) {
	return nil, errors.New("discovery unavailable")
}

func TestCollectVerticalPodAutoscalers(t *testing.T) {
	auto := vpaObject("payments", "checkout-api-vpa", map[string]any{
		"targetRef":    map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "checkout-api"},
		"updatePolicy": map[string]any{"updateMode": "Auto"},
	})
	off := vpaObject("search", "search-indexer-vpa", map[string]any{
		"targetRef":    map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "search-indexer"},
		"updatePolicy": map[string]any{"updateMode": "Off"},
	})

	complete, got := CollectVerticalPodAutoscalers(context.Background(), vpaDiscovery("autoscaling.k8s.io/v1"), newVPAFakeClient(auto, off))
	if !complete {
		t.Fatal("vpa list incomplete")
	}

	want := []VPAInfo{
		{Namespace: "payments", Name: "checkout-api-vpa", UpdateMode: "Auto", Target: VPATarget{Kind: "Deployment", Name: "checkout-api"}},
		{Namespace: "search", Name: "search-indexer-vpa", UpdateMode: "Off", Target: VPATarget{Kind: "StatefulSet", Name: "search-indexer"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("vpas = %+v, want %+v", got, want)
	}

	// The backend is built against this exact wire shape.
	data, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	const wantJSON = `{"namespace":"payments","name":"checkout-api-vpa","update_mode":"Auto","target":{"kind":"Deployment","name":"checkout-api"}}`
	if string(data) != wantJSON {
		t.Errorf("json = %s, want %s", data, wantJSON)
	}
}

func TestCollectVerticalPodAutoscalers_DefaultsUpdateModeToRecreate(t *testing.T) {
	noPolicy := vpaObject("default", "api-vpa", map[string]any{
		"targetRef": map[string]any{"kind": "Deployment", "name": "api"},
	})
	policyWithoutMode := vpaObject("default", "worker-vpa", map[string]any{
		"targetRef":    map[string]any{"kind": "Deployment", "name": "worker"},
		"updatePolicy": map[string]any{"minReplicas": int64(2)},
	})

	complete, got := CollectVerticalPodAutoscalers(context.Background(), vpaDiscovery("autoscaling.k8s.io/v1"), newVPAFakeClient(noPolicy, policyWithoutMode))
	if !complete {
		t.Fatal("vpa list incomplete")
	}

	if len(got) != 2 || got[0].UpdateMode != "Recreate" || got[1].UpdateMode != "Recreate" {
		t.Fatalf("vpas = %+v, want both in update mode Recreate", got)
	}
}

func TestCollectVerticalPodAutoscalers_ListErrors(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		disco        discovery.DiscoveryInterface
		wantComplete bool
		wantJSON     string
		wantLog      string
	}{
		{name: "crd not installed", err: apierrors.NewNotFound(vpaGVR.GroupResource(), ""), disco: vpaDiscovery(), wantComplete: true, wantJSON: "[]", wantLog: "vpa_crd_not_installed"},
		{name: "group served without v1", err: apierrors.NewNotFound(vpaGVR.GroupResource(), ""), disco: vpaDiscovery("autoscaling.k8s.io/v1beta2"), wantComplete: false, wantJSON: "[]", wantLog: "vpa_list_failed"},
		{name: "forbidden", err: apierrors.NewForbidden(vpaGVR.GroupResource(), "", nil), disco: vpaDiscovery("autoscaling.k8s.io/v1"), wantComplete: false, wantJSON: "[]", wantLog: "vpa_list_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			orig := vpaLog
			vpaLog = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
			defer func() { vpaLog = orig }()

			dynClient := newVPAFakeClient()
			dynClient.PrependReactor("list", "verticalpodautoscalers", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tt.err
			})

			complete, got := CollectVerticalPodAutoscalers(context.Background(), tt.disco, dynClient)

			if complete != tt.wantComplete {
				t.Fatalf("complete = %v, want %v", complete, tt.wantComplete)
			}
			if data, _ := json.Marshal(got); string(data) != tt.wantJSON {
				t.Fatalf("vpas json = %s, want %s", data, tt.wantJSON)
			}
			if !strings.Contains(logs.String(), tt.wantLog) {
				t.Errorf("logs = %s, want %s", logs.String(), tt.wantLog)
			}
			warned := strings.Contains(logs.String(), `"level":"WARN"`)
			if warned != !tt.wantComplete {
				t.Errorf("warned = %v, want %v; logs: %s", warned, !tt.wantComplete, logs.String())
			}
		})
	}
}

func TestCollectVerticalPodAutoscalers_EmptyDiscoveryOnNotFoundIsIncomplete(t *testing.T) {
	dynClient := newVPAFakeClient()
	dynClient.PrependReactor("list", "verticalpodautoscalers", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(vpaGVR.GroupResource(), "")
	})
	client := k8sfake.NewSimpleClientset()
	client.Discovery().(*fakediscovery.FakeDiscovery).Resources = nil
	complete, got := CollectVerticalPodAutoscalers(context.Background(), client.Discovery(), dynClient)
	if complete {
		t.Fatal("empty discovery reported a complete VPA list")
	}
	if data, _ := json.Marshal(got); string(data) != "[]" {
		t.Fatalf("vpas json = %s, want []", data)
	}
}

func TestCollectVerticalPodAutoscalers_DiscoveryErrorOnNotFoundIsIncomplete(t *testing.T) {
	dynClient := newVPAFakeClient()
	dynClient.PrependReactor("list", "verticalpodautoscalers", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(vpaGVR.GroupResource(), "")
	})
	complete, got := CollectVerticalPodAutoscalers(context.Background(), failingDiscovery{vpaDiscovery()}, dynClient)
	if complete {
		t.Fatal("discovery failure reported a complete VPA list")
	}
	if data, _ := json.Marshal(got); string(data) != "[]" {
		t.Fatalf("vpas json = %s, want []", data)
	}
}

func TestCollectVerticalPodAutoscalers_NilClient(t *testing.T) {
	complete, got := CollectVerticalPodAutoscalers(context.Background(), vpaDiscovery(), nil)
	if complete {
		t.Fatal("nil client reported a complete list")
	}
	if data, _ := json.Marshal(got); string(data) != "[]" {
		t.Fatalf("vpas json = %s, want []", data)
	}
}
