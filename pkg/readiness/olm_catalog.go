package readiness

import "context"

// LifecycleSchema is the FBC schema identifier for operator lifecycle data.
const LifecycleSchema = "io.openshift.operators.lifecycles.v1alpha1"

// OLMCatalogQuerier fetches bundle and lifecycle data for packages from OLM catalogs.
// Implementations are expected per OLM generation (CatalogSource for v0, ClusterCatalog for v1).
// Query must return only the catalogs an operator can install from, in preference order:
// BuildLifecycle reads the installed version's lifecycle from the first catalog that has it.
type OLMCatalogQuerier interface {
	Query(ctx context.Context, catalogs []CatalogSourceInfo, packages []string) (CatalogData, error)
}

// CatalogSourceInfo identifies a catalog to query. Namespace is empty for cluster-scoped ClusterCatalogs.
type CatalogSourceInfo struct {
	Name      string
	Namespace string
	Priority  int
}

// CatalogData holds the query results for every requested catalog.
type CatalogData struct {
	Catalogs []CatalogResult
}

// CatalogResult holds the packages found in one catalog, or the error that prevented reading it.
type CatalogResult struct {
	Catalog  CatalogSourceInfo
	Error    string
	Packages map[string]PackageData
}

// PackageData holds a package's bundles and its lifecycle record. Lifecycle is nil when the catalog has none.
type PackageData struct {
	Bundles   []Bundle
	Lifecycle *LifecyclePackage
	Error     string
}

// Bundle is a single installable bundle of a package.
type Bundle struct {
	Name     string
	Version  string
	Channels []string
}

// LifecyclePackage mirrors the io.openshift.operators.lifecycles.v1alpha1 FBC blob.
type LifecyclePackage struct {
	Schema   string             `json:"schema"`
	Package  string             `json:"package"`
	Versions []LifecycleVersion `json:"versions"`
}

// LifecycleVersion holds the phases and platform compatibility of one major.minor operator version.
type LifecycleVersion struct {
	Name                  string              `json:"name"`
	Phases                []LifecyclePhase    `json:"phases"`
	PlatformCompatibility []LifecyclePlatform `json:"platformCompatibility,omitempty"`
}

// LifecyclePhase is a support phase. Dates use YYYY-MM-DD and may be empty when open-ended.
type LifecyclePhase struct {
	Name      string `json:"name"`
	StartDate string `json:"startDate,omitempty"`
	EndDate   string `json:"endDate,omitempty"`
}

// LifecyclePlatform lists the major.minor platform versions (e.g. openshift 5.0) a version supports.
type LifecyclePlatform struct {
	Name     string   `json:"name"`
	Versions []string `json:"versions"`
}
