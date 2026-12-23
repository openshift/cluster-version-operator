package readiness

import (
	"context"
	"fmt"
	"sync"
	"time"

	"k8s.io/client-go/dynamic"
)

// clusterCatalogQueryTimeout bounds the time spent on one ClusterCatalog. A variable so tests can shorten it.
var clusterCatalogQueryTimeout = 15 * time.Second

// OLMv1Querier reads bundles and lifecycle data from OLMv1 ClusterCatalogs, through the catalog content catalogd serves.
type OLMv1Querier struct {
	dc dynamic.Interface
}

// NewOLMv1Querier returns a querier that reads ClusterCatalogs and their catalogd endpoints with dc.
func NewOLMv1Querier(dc dynamic.Interface) *OLMv1Querier {
	return &OLMv1Querier{dc: dc}
}

// Query returns, for each ClusterCatalog in order, the requested packages it serves. Packages a catalog does not serve are omitted.
// Catalogs are queried in parallel: they share one catalogd, so a catalogd problem would otherwise cost every catalog its
// full timeout in turn. Failures never fail the query: they are reported in CatalogResult.Error or PackageData.Error.
func (q *OLMv1Querier) Query(ctx context.Context, catalogs []CatalogSourceInfo, packages []string) (CatalogData, error) {
	results := make([]CatalogResult, len(catalogs))
	var wg sync.WaitGroup
	for i, cat := range catalogs {
		wg.Go(func() { results[i] = q.queryCatalog(ctx, cat, packages) })
	}
	wg.Wait()
	return CatalogData{Catalogs: results}, nil
}

// queryCatalog reads one ClusterCatalog's content (its /api/v1/all stream) and keeps the requested packages.
func (q *OLMv1Querier) queryCatalog(ctx context.Context, cat CatalogSourceInfo, packages []string) CatalogResult {
	ctx, cancel := context.WithTimeout(ctx, clusterCatalogQueryTimeout)
	defer cancel()
	failed := func(err error) CatalogResult { return CatalogResult{Catalog: cat, Error: err.Error()} }

	target, err := clusterCatalogTarget(ctx, q.dc, cat.Name)
	if err != nil {
		return failed(err)
	}
	body, err := fetchCatalog(ctx, target)
	if err != nil {
		return failed(err)
	}
	defer func() { _ = body.Close() }()
	pkgs, err := catalogPackages(body, packages)
	if err != nil {
		return failed(fmt.Errorf("read cluster catalog %s: %w", cat.Name, err))
	}
	return CatalogResult{Catalog: cat, Packages: pkgs}
}
