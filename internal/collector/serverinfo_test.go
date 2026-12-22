package collector

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// newDiscoveryClient returns a fake clientset whose discovery API reports gitVersion and serves the
// given core v1 resource names.
func newDiscoveryClient(gitVersion string, v1Resources ...string) *k8sfake.Clientset {
	client := k8sfake.NewSimpleClientset()
	resources := make([]metav1.APIResource, 0, len(v1Resources))
	for _, name := range v1Resources {
		resources = append(resources, metav1.APIResource{Name: name})
	}
	fd := client.Discovery().(*fakediscovery.FakeDiscovery)
	fd.FakedServerVersion = &version.Info{GitVersion: gitVersion}
	fd.Resources = []*metav1.APIResourceList{{GroupVersion: "v1", APIResources: resources}}
	return client
}

func newTestServerInfoCache(now *time.Time) *serverInfoCache {
	return &serverInfoCache{now: func() time.Time { return *now }}
}

func payloadJSON(t *testing.T, serverVersion string, resize *bool) string {
	t.Helper()
	data, err := json.Marshal(ClusterMetricsPayload{ServerVersion: serverVersion, ResizeSubresourceAvailable: resize})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCollectServerInfo_BothPresent(t *testing.T) {
	now := time.Now()
	cache := newTestServerInfoCache(&now)

	serverVersion, resize := cache.get(newDiscoveryClient("v1.33.4", "pods", "pods/resize").Discovery())

	if serverVersion != "v1.33.4" {
		t.Errorf("server_version = %q, want v1.33.4", serverVersion)
	}
	if resize == nil || !*resize {
		t.Errorf("resize_subresource_available = %v, want true", resize)
	}
	out := payloadJSON(t, serverVersion, resize)
	if !strings.Contains(out, `"server_version":"v1.33.4"`) || !strings.Contains(out, `"resize_subresource_available":true`) {
		t.Errorf("payload JSON = %s, want server_version and resize_subresource_available keys", out)
	}
}

func TestCollectServerInfo_ResizeAbsent(t *testing.T) {
	now := time.Now()
	cache := newTestServerInfoCache(&now)

	serverVersion, resize := cache.get(newDiscoveryClient("v1.31.9", "pods", "pods/status").Discovery())

	if serverVersion != "v1.31.9" {
		t.Errorf("server_version = %q, want v1.31.9", serverVersion)
	}
	// Absent is a real answer (false), not an unknown (nil): the payload must carry it.
	if resize == nil || *resize {
		t.Errorf("resize_subresource_available = %v, want false", resize)
	}
	if out := payloadJSON(t, serverVersion, resize); !strings.Contains(out, `"resize_subresource_available":false`) {
		t.Errorf("payload JSON = %s, want resize_subresource_available:false", out)
	}
}

func TestCollectServerInfo_DiscoveryErrorOmitsFieldsAndLogsOnce(t *testing.T) {
	var logBuf bytes.Buffer
	originalLog := collectorLog
	collectorLog = slog.New(slog.NewJSONHandler(&logBuf, nil))
	t.Cleanup(func() { collectorLog = originalLog })

	client := newDiscoveryClient("v1.33.4", "pods", "pods/resize")
	discoveryDown := true
	client.PrependReactor("get", "version", func(k8stesting.Action) (bool, runtime.Object, error) {
		if discoveryDown {
			return true, nil, errors.New("connection refused")
		}
		return false, nil, nil
	})
	now := time.Now()
	cache := newTestServerInfoCache(&now)

	for i := 0; i < 3; i++ {
		serverVersion, resize := cache.get(client.Discovery())
		if serverVersion != "" || resize != nil {
			t.Fatalf("call %d: got %q/%v, want both empty while discovery fails", i, serverVersion, resize)
		}
		now = now.Add(time.Minute)
	}
	if out := payloadJSON(t, "", nil); strings.Contains(out, "server_version") || strings.Contains(out, "resize_subresource_available") {
		t.Errorf("payload JSON = %s, want neither key when discovery failed", out)
	}
	if got := strings.Count(logBuf.String(), "server_info_discovery_failed"); got != 1 {
		t.Errorf("warning logged %d times across 3 failing snapshots, want once: %s", got, logBuf.String())
	}

	// The next snapshot retries as soon as discovery is back, without waiting out the interval.
	discoveryDown = false
	serverVersion, resize := cache.get(client.Discovery())
	if serverVersion != "v1.33.4" || resize == nil || !*resize {
		t.Errorf("after recovery got %q/%v, want v1.33.4/true", serverVersion, resize)
	}
}

func TestCollectServerInfo_EmptyV1ResourceListOmitsFields(t *testing.T) {
	now := time.Now()
	cache := newTestServerInfoCache(&now)

	// client-go turns a 404 on /api/v1 into an empty resource list and a nil error.
	serverVersion, resize := cache.get(newDiscoveryClient("v1.33.4").Discovery())
	if serverVersion != "" || resize != nil {
		t.Fatalf("got %q/%v, want both empty when the v1 resource list is empty", serverVersion, resize)
	}
}

func TestCollectServerInfo_CachesForRefreshInterval(t *testing.T) {
	client := newDiscoveryClient("v1.33.4", "pods", "pods/resize")
	versionCalls := 0
	client.PrependReactor("get", "version", func(k8stesting.Action) (bool, runtime.Object, error) {
		versionCalls++
		return false, nil, nil
	})
	now := time.Now()
	cache := newTestServerInfoCache(&now)

	for i := 0; i < 9; i++ { // nine one-minute snapshots stay inside the ten-minute interval
		cache.get(client.Discovery())
		now = now.Add(time.Minute)
	}
	if versionCalls != 1 {
		t.Errorf("discovery called %d times within the refresh interval, want 1", versionCalls)
	}

	now = now.Add(serverInfoRefreshInterval)
	cache.get(client.Discovery())
	if versionCalls != 2 {
		t.Errorf("discovery called %d times after the refresh interval, want 2", versionCalls)
	}
}
