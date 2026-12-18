package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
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

func TestCollectVerticalPodAutoscalers(t *testing.T) {
	auto := vpaObject("payments", "checkout-api-vpa", map[string]any{
		"targetRef":    map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "checkout-api"},
		"updatePolicy": map[string]any{"updateMode": "Auto"},
	})
	off := vpaObject("search", "search-indexer-vpa", map[string]any{
		"targetRef":    map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "search-indexer"},
		"updatePolicy": map[string]any{"updateMode": "Off"},
	})

	complete, got := CollectVerticalPodAutoscalers(context.Background(), newVPAFakeClient(auto, off))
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

	complete, got := CollectVerticalPodAutoscalers(context.Background(), newVPAFakeClient(noPolicy, policyWithoutMode))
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
		wantComplete bool
		wantJSON     string
		wantLog      string
	}{
		{name: "crd not installed", err: apierrors.NewNotFound(vpaGVR.GroupResource(), ""), wantComplete: true, wantJSON: "[]", wantLog: "vpa_crd_not_installed"},
		{name: "forbidden", err: apierrors.NewForbidden(vpaGVR.GroupResource(), "", nil), wantComplete: false, wantJSON: "[]", wantLog: "vpa_list_failed"},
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

			complete, got := CollectVerticalPodAutoscalers(context.Background(), dynClient)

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

func TestCollectVerticalPodAutoscalers_NilClient(t *testing.T) {
	complete, got := CollectVerticalPodAutoscalers(context.Background(), nil)
	if complete {
		t.Fatal("nil client reported a complete list")
	}
	if data, _ := json.Marshal(got); string(data) != "[]" {
		t.Fatalf("vpas json = %s, want []", data)
	}
}
