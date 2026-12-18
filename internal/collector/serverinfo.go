package collector

import (
	"fmt"
	"sync"
	"time"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
)

// serverInfoRefreshInterval bounds how often the discovery API is asked for the control plane
// version and the pods/resize subresource. The snapshot runs every minute and neither answer
// changes outside a control plane upgrade, so one lookup every ten minutes is plenty.
const serverInfoRefreshInterval = 10 * time.Minute

// serverInfoCache is the per-process cache behind CollectServerInfo. A failed lookup is logged once
// (not again until a lookup succeeds) and retried on the next snapshot rather than after a full
// interval, so a transient failure at startup doesn't blank the fields for ten minutes.
type serverInfoCache struct {
	mu          sync.Mutex
	now         func() time.Time
	fetchedAt   time.Time // zero until the first successful lookup, and reset to zero on failure
	version     string
	resize      *bool
	errorLogged bool
}

var defaultServerInfo = &serverInfoCache{now: time.Now}

// CollectServerInfo reports the control plane's GitVersion (e.g. "v1.33.4") and whether the core v1
// group serves the pods/resize subresource, i.e. whether in-place pod resize is available. Answers
// come from the discovery API and are cached per process for serverInfoRefreshInterval. When
// discovery fails both come back empty so the payload omits them; the snapshot itself never fails.
func CollectServerInfo(client kubernetes.Interface) (serverVersion string, resizeSubresourceAvailable *bool) {
	return defaultServerInfo.get(client.Discovery())
}

func (c *serverInfoCache) get(disco discovery.DiscoveryInterface) (string, *bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	if !c.fetchedAt.IsZero() && now.Sub(c.fetchedAt) < serverInfoRefreshInterval {
		return c.version, c.resize
	}

	version, resize, err := fetchServerInfo(disco)
	if err != nil {
		if !c.errorLogged {
			collectorLog.Warn("server_info_discovery_failed", "error", err)
			c.errorLogged = true
		}
		c.fetchedAt = time.Time{}
		c.version, c.resize = "", nil
		return "", nil
	}
	c.errorLogged = false
	c.fetchedAt = now
	c.version, c.resize = version, &resize
	collectorLog.Info("server_info", "server_version", version, "resize_subresource_available", resize)
	return c.version, c.resize
}

// fetchServerInfo asks the discovery API for the server version and the core v1 resource list.
// Neither call needs any ClusterRole rule: /version and /api/v1 are covered by the default
// system:discovery binding for every authenticated service account.
func fetchServerInfo(disco discovery.DiscoveryInterface) (version string, resizeServed bool, err error) {
	info, err := disco.ServerVersion()
	if err != nil {
		return "", false, fmt.Errorf("server version: %w", err)
	}
	resources, err := disco.ServerResourcesForGroupVersion("v1")
	if err != nil {
		return "", false, fmt.Errorf("v1 resources: %w", err)
	}
	// client-go turns a 404 on /api/v1 into an empty list and a nil error. A real
	// core v1 discovery document always lists resources such as pods.
	if resources == nil || len(resources.APIResources) == 0 {
		return "", false, fmt.Errorf("v1 resources: empty list")
	}
	for _, r := range resources.APIResources {
		if r.Name == "pods/resize" {
			return info.GitVersion, true, nil
		}
	}
	return info.GitVersion, false, nil
}
