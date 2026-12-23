package readiness

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

// serviceCAConfigMap is the ConfigMap that OpenShift publishes in every namespace with the service-serving CA,
// which signs catalogd's serving certificate.
const serviceCAConfigMap = "openshift-service-ca.crt"

// endpointAttemptTimeout bounds connecting to one catalogd endpoint and getting its response headers.
// A variable so tests can shorten it.
var endpointAttemptTimeout = 5 * time.Second

// catalogdTarget is where a ClusterCatalog's content can be read: the path on every endpoint of the catalogd Service,
// verified against the Service's DNS name.
type catalogdTarget struct {
	serverName string
	path       string
	addrs      []string
	roots      *x509.CertPool
}

// clusterCatalogTarget resolves a Serving ClusterCatalog's status.urls.base to the ready endpoints of the Service behind it.
// CVO runs on the host network without cluster DNS, so the .svc host is only used for TLS verification and pods are dialed directly.
func clusterCatalogTarget(ctx context.Context, dc dynamic.Interface, name string) (catalogdTarget, error) {
	cc, err := GetResource(ctx, dc, GVRClusterCatalog, name)
	if err != nil {
		return catalogdTarget{}, err
	}
	if c := GetConditions(cc)["Serving"]; c.Status != "True" {
		return catalogdTarget{}, fmt.Errorf("cluster catalog %s is not serving (reason %q)", name, c.Reason)
	}
	base, err := url.Parse(NestedString(cc.Object, "status", "urls", "base"))
	if err != nil || base.Host == "" {
		return catalogdTarget{}, fmt.Errorf("cluster catalog %s has no valid base URL", name)
	}
	svcName, svcNamespace, ok := strings.Cut(strings.TrimSuffix(base.Hostname(), ".svc"), ".")
	if !ok || !strings.HasSuffix(base.Hostname(), ".svc") {
		return catalogdTarget{}, fmt.Errorf("cluster catalog %s base URL host %q is not a service name", name, base.Hostname())
	}
	addrs, err := serviceEndpoints(ctx, dc, svcNamespace, svcName, urlPort(base))
	if err != nil {
		return catalogdTarget{}, err
	}
	roots, err := serviceCA(ctx, dc, svcNamespace)
	if err != nil {
		return catalogdTarget{}, err
	}
	return catalogdTarget{serverName: base.Hostname(), path: base.Path + "/api/v1/all", addrs: addrs, roots: roots}, nil
}

// urlPort returns the URL's port, defaulting to 443.
func urlPort(u *url.URL) int64 {
	if p, err := strconv.ParseInt(u.Port(), 10, 32); err == nil {
		return p
	}
	return 443
}

// serviceEndpoints returns host:port for every ready endpoint behind a Service port.
// The Service port is mapped to the endpoint port by name, as kube-proxy does.
func serviceEndpoints(ctx context.Context, dc dynamic.Interface, namespace, name string, port int64) ([]string, error) {
	svc, err := GetNamespacedResource(ctx, dc, GVRService, namespace, name)
	if err != nil {
		return nil, err
	}
	portName, found := "", false
	for _, p := range NestedSlice(svc.Object, "spec", "ports") {
		if pm, ok := p.(map[string]any); ok && NestedInt64(pm, "port") == port {
			portName, found = NestedString(pm, "name"), true
		}
	}
	if !found {
		return nil, fmt.Errorf("service %s/%s has no port %d", namespace, name, port)
	}
	endpointSlices, err := ListNamespacedResources(ctx, dc, GVREndpointSlice, namespace, "kubernetes.io/service-name="+name)
	if err != nil {
		return nil, err
	}
	var addrs []string
	for _, s := range endpointSlices {
		targetPort, ok := slicePort(s.Object, portName)
		if !ok {
			continue
		}
		for _, e := range NestedSlice(s.Object, "endpoints") {
			em, ok := e.(map[string]any)
			if !ok || !endpointReady(em) {
				continue
			}
			for _, a := range NestedSlice(em, "addresses") {
				if ip, ok := a.(string); ok {
					addrs = append(addrs, net.JoinHostPort(ip, strconv.FormatInt(targetPort, 10)))
				}
			}
		}
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("service %s/%s has no ready endpoints", namespace, name)
	}
	return addrs, nil
}

// slicePort returns the number of the EndpointSlice port with the given name.
func slicePort(slice map[string]any, name string) (int64, bool) {
	for _, p := range NestedSlice(slice, "ports") {
		if pm, ok := p.(map[string]any); ok && NestedString(pm, "name") == name {
			return NestedInt64(pm, "port"), true
		}
	}
	return 0, false
}

// endpointReady reports whether an EndpointSlice endpoint is ready; an unset ready condition means ready.
func endpointReady(e map[string]any) bool {
	ready, found, _ := unstructured.NestedBool(e, "conditions", "ready")
	return !found || ready
}

// serviceCA returns the service-serving CA from the namespace's openshift-service-ca.crt ConfigMap.
func serviceCA(ctx context.Context, dc dynamic.Interface, namespace string) (*x509.CertPool, error) {
	cm, err := GetNamespacedResource(ctx, dc, GVRConfigMap, namespace, serviceCAConfigMap)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(NestedString(cm.Object, "data", "service-ca.crt"))) {
		return nil, fmt.Errorf("configmap %s/%s has no service CA", namespace, serviceCAConfigMap)
	}
	return roots, nil
}

// fetchCatalog GETs the catalog content from each endpoint in turn and returns the first 200 response body.
// catalogd serves content only from the replica that unpacked it (the leader), so the others answer 404.
// Each attempt must connect and get response headers within endpointAttemptTimeout in total, so a slow or hung
// endpoint cannot use up the catalog's budget before the next one is tried; the body download is bounded only by ctx.
// Compression is disabled: catalogd gzips on the fly, which made a 1.76 GB catalog take 14 s instead of 3 s.
// Keep-alives are disabled because the transport is not reused: an idle connection would never be closed.
// The caller must close the body.
func fetchCatalog(ctx context.Context, t catalogdTarget) (io.ReadCloser, error) {
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig:    &tls.Config{ServerName: t.serverName, RootCAs: t.roots},
		DisableCompression: true,
		DisableKeepAlives:  true,
	}}
	var failures []string
	for _, addr := range t.addrs {
		body, err := fetchFrom(ctx, client, addr, t)
		if err == nil {
			return body, nil
		}
		failures = append(failures, fmt.Sprintf("%s: %v", addr, err))
	}
	return nil, fmt.Errorf("no catalogd endpoint served %s: %s", t.path, strings.Join(failures, "; "))
}

// fetchFrom GETs the catalog content from one endpoint; any status other than 200 is an error.
// The attempt is cancelled if the response headers do not arrive within endpointAttemptTimeout; after that,
// only ctx bounds the body.
func fetchFrom(ctx context.Context, client *http.Client, addr string, t catalogdTarget) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+addr+t.path, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Host = t.serverName
	timer := time.AfterFunc(endpointAttemptTimeout, cancel)
	resp, err := client.Do(req)
	if !timer.Stop() {
		if err == nil {
			_ = resp.Body.Close()
		}
		cancel()
		return nil, fmt.Errorf("no response headers within %s", endpointAttemptTimeout)
	}
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return cancelOnClose{ReadCloser: resp.Body, cancel: cancel}, nil
}

// cancelOnClose is a response body that releases its request's context when closed.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

// Close closes the body and releases the request's context.
func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}
