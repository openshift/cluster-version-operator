package readiness

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"k8s.io/client-go/dynamic"
)

// catalogQueryTimeout bounds the time spent on one catalog. A variable so tests can shorten it.
var catalogQueryTimeout = 15 * time.Second

// OLMv0Querier reads bundles and lifecycle data from OLMv0 CatalogSources.
// Bundles come from the catalog's PackageManifests; lifecycle data comes from the catalog's gRPC registry server.
type OLMv0Querier struct {
	dc      dynamic.Interface
	newConn func(addr string) (*grpc.ClientConn, error)
}

// NewOLMv0Querier returns a querier that connects to catalog registry servers over plaintext gRPC, as OLM does.
func NewOLMv0Querier(dc dynamic.Interface) *OLMv0Querier {
	return &OLMv0Querier{dc: dc, newConn: func(addr string) (*grpc.ClientConn, error) {
		return grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}}
}

// Query returns, for each catalog in order, the requested packages it serves. Packages a catalog does not serve are omitted.
// Catalogs are queried in parallel, so several unreachable catalogs cost about one catalog timeout instead of one each.
// Failures never fail the query: they are reported in CatalogResult.Error or PackageData.Error.
func (q *OLMv0Querier) Query(ctx context.Context, catalogs []CatalogSourceInfo, packages []string) (CatalogData, error) {
	results := make([]CatalogResult, len(catalogs))
	var wg sync.WaitGroup
	for i, cat := range catalogs {
		wg.Go(func() { results[i] = q.queryCatalog(ctx, cat, packages) })
	}
	wg.Wait()
	return CatalogData{Catalogs: results}, nil
}

// queryCatalog reads one catalog. A catalog that cannot be read or reached yields only an error;
// a catalog without the lifecycle endpoint still yields bundles, with a per-package error.
func (q *OLMv0Querier) queryCatalog(ctx context.Context, cat CatalogSourceInfo, packages []string) CatalogResult {
	ctx, cancel := context.WithTimeout(ctx, catalogQueryTimeout)
	defer cancel()
	failed := func(err error) CatalogResult { return CatalogResult{Catalog: cat, Error: err.Error()} }

	bundles, err := catalogBundles(ctx, q.dc, cat)
	if err != nil {
		return failed(fmt.Errorf("list package manifests: %w", err))
	}
	addr, err := catalogAddress(ctx, q.dc, cat)
	if err != nil {
		return failed(err)
	}
	conn, err := q.newConn(addr)
	if err != nil {
		return failed(err)
	}
	defer func() { _ = conn.Close() }()

	result := CatalogResult{Catalog: cat, Packages: map[string]PackageData{}}
	for _, pkg := range packages {
		b, ok := bundles[pkg]
		if !ok {
			continue
		}
		pd := PackageData{Bundles: b}
		pd.Lifecycle, err = packageLifecycle(ctx, conn, pkg)
		switch status.Code(err) {
		case codes.OK:
		case codes.Unimplemented:
			pd.Error = "catalog does not support lifecycle queries"
		case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
			return failed(fmt.Errorf("query lifecycle data at %s: %w", addr, err))
		default:
			pd.Error = err.Error()
		}
		result.Packages[pkg] = pd
	}
	return result
}

// packageLifecycle returns the package's lifecycle record from a catalog registry server, or nil if the catalog has none.
func packageLifecycle(ctx context.Context, conn grpc.ClientConnInterface, pkg string) (*LifecyclePackage, error) {
	blobs, err := listCustomSchemas(ctx, conn, LifecycleSchema, pkg)
	if err != nil || len(blobs) == 0 {
		return nil, err
	}
	data, err := protojson.Marshal(blobs[0])
	if err != nil {
		return nil, err
	}
	lc := &LifecyclePackage{}
	if err := json.Unmarshal(data, lc); err != nil {
		return nil, fmt.Errorf("decode lifecycle data: %w", err)
	}
	return lc, nil
}

// catalogAddress returns the host:port of an OLMv0 catalog's gRPC registry server, or an error if OLM does not
// report the catalog's connection as READY. An unreachable catalog has no PackageManifests either, so without
// this check it would look like a catalog that does not serve the requested packages.
// A CatalogSource spec.address is used as-is. Otherwise the address is the ClusterIP of the catalog's
// registry Service: CVO runs on the host network without cluster DNS, so the status .svc name does not resolve.
func catalogAddress(ctx context.Context, dc dynamic.Interface, cat CatalogSourceInfo) (string, error) {
	cs, err := GetNamespacedResource(ctx, dc, GVRCatalogSource, cat.Namespace, cat.Name)
	if err != nil {
		return "", err
	}
	if state := NestedString(cs.Object, "status", "connectionState", "lastObservedState"); state != "READY" {
		return "", fmt.Errorf("catalog source %s/%s is not ready (state %q)", cat.Namespace, cat.Name, state)
	}
	if addr := NestedString(cs.Object, "spec", "address"); addr != "" {
		return addr, nil
	}
	svcName := NestedString(cs.Object, "status", "registryService", "serviceName")
	svcNamespace := NestedString(cs.Object, "status", "registryService", "serviceNamespace")
	port := NestedString(cs.Object, "status", "registryService", "port")
	if svcName == "" || svcNamespace == "" || port == "" {
		return "", fmt.Errorf("catalog source %s/%s has no registry service", cat.Namespace, cat.Name)
	}
	svc, err := GetNamespacedResource(ctx, dc, GVRService, svcNamespace, svcName)
	if err != nil {
		return "", err
	}
	clusterIP := NestedString(svc.Object, "spec", "clusterIP")
	if clusterIP == "" {
		return "", fmt.Errorf("service %s/%s has no cluster IP", svcNamespace, svcName)
	}
	return net.JoinHostPort(clusterIP, port), nil
}

// catalogBundles returns the bundles of every package in an OLMv0 catalog, keyed by package name.
// It reads the catalog's PackageManifests, selected by the catalog and catalog-namespace labels,
// so same-named packages from other catalogs are never included.
func catalogBundles(ctx context.Context, dc dynamic.Interface, cat CatalogSourceInfo) (map[string][]Bundle, error) {
	selector := fmt.Sprintf("catalog=%s,catalog-namespace=%s", cat.Name, cat.Namespace)
	pms, err := ListNamespacedResources(ctx, dc, GVRPackageManifest, cat.Namespace, selector)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]Bundle, len(pms))
	for _, pm := range pms {
		out[pm.GetName()] = packageBundles(pm.Object)
	}
	return out, nil
}

// packageBundles merges a PackageManifest's channel entries into bundles, each listing every channel it belongs to.
// Bundles keep the order in which they first appear.
func packageBundles(pm map[string]any) []Bundle {
	var bundles []Bundle
	index := map[string]int{}
	for _, ch := range NestedSlice(pm, "status", "channels") {
		chMap, ok := ch.(map[string]any)
		if !ok {
			continue
		}
		channel := NestedString(chMap, "name")
		for _, e := range NestedSlice(chMap, "entries") {
			entry, ok := e.(map[string]any)
			if !ok {
				continue
			}
			name := NestedString(entry, "name")
			i, seen := index[name]
			if !seen {
				i = len(bundles)
				index[name] = i
				bundles = append(bundles, Bundle{Name: name, Version: NestedString(entry, "version")})
			}
			bundles[i].Channels = append(bundles[i].Channels, channel)
		}
	}
	return bundles
}
