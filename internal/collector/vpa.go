package collector

import (
	"context"
	"log/slog"
	"os"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var vpaLog = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

// VPATarget is the workload a VerticalPodAutoscaler manages (spec.targetRef).
type VPATarget struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// VPAInfo is one autoscaling.k8s.io/v1 VerticalPodAutoscaler. Pump uses it to refuse to apply a policy
// to a workload whose requests another autoscaler already rewrites (any UpdateMode other than "Off").
type VPAInfo struct {
	Namespace  string    `json:"namespace"`
	Name       string    `json:"name"`
	UpdateMode string    `json:"update_mode"` // spec.updatePolicy.updateMode; "Auto" when unset, as the VPA API defaults it
	Target     VPATarget `json:"target"`
}

var vpaGVR = schema.GroupVersionResource{
	Group:    "autoscaling.k8s.io",
	Version:  "v1",
	Resource: "verticalpodautoscalers",
}

// defaultVPAUpdateMode is what the VPA API applies when spec.updatePolicy.updateMode is unset.
const defaultVPAUpdateMode = "Auto"

// CollectVerticalPodAutoscalers lists every VerticalPodAutoscaler in the cluster. It never fails the
// snapshot: when the VPA CRD is not installed (the API server answers 404, or no kind matches) or the
// list fails for any other reason, it returns an empty, non-nil list so the payload still carries
// "vertical_pod_autoscalers": [].
func CollectVerticalPodAutoscalers(ctx context.Context, dynClient dynamic.Interface) []VPAInfo {
	vpas := []VPAInfo{}
	if dynClient == nil {
		return vpas
	}
	list, err := dynClient.Resource(vpaGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			vpaLog.Debug("vpa_crd_not_installed", "error", err)
		} else {
			vpaLog.Warn("vpa_list_failed", "error", err)
		}
		return vpas
	}
	for i := range list.Items {
		vpas = append(vpas, vpaFromUnstructured(&list.Items[i]))
	}
	vpaLog.Info("vpas_collected", "count", len(vpas))
	return vpas
}

func vpaFromUnstructured(obj *unstructured.Unstructured) VPAInfo {
	info := VPAInfo{
		Namespace:  obj.GetNamespace(),
		Name:       obj.GetName(),
		UpdateMode: defaultVPAUpdateMode,
	}
	if mode, ok, _ := unstructured.NestedString(obj.Object, "spec", "updatePolicy", "updateMode"); ok && mode != "" {
		info.UpdateMode = mode
	}
	info.Target.Kind, _, _ = unstructured.NestedString(obj.Object, "spec", "targetRef", "kind")
	info.Target.Name, _, _ = unstructured.NestedString(obj.Object, "spec", "targetRef", "name")
	return info
}
