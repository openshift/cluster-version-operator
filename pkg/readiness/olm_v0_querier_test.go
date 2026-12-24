package readiness

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/structpb"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// loadObject reads a captured cluster object fixture. Numbers decode as int64, as from the API server.
func loadObject(t *testing.T, path string) *unstructured.Unstructured {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	obj := &unstructured.Unstructured{}
	if err := obj.UnmarshalJSON(data); err != nil {
		t.Fatal(err)
	}
	return obj
}

// packageManifest builds a PackageManifest served by the given catalog, with channels mapping to bundle names.
// Each bundle's version is its name, which keeps the test tables short.
func packageManifest(name, catalog, catalogNamespace string, channels map[string][]string) *unstructured.Unstructured {
	var chs []any
	for _, ch := range []string{"fast", "stable"} {
		var entries []any
		for _, b := range channels[ch] {
			entries = append(entries, map[string]any{"name": b, "version": b})
		}
		if entries != nil {
			chs = append(chs, map[string]any{"name": ch, "entries": entries})
		}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "packages.operators.coreos.com/v1", "kind": "PackageManifest",
		"metadata": map[string]any{
			"name": name, "namespace": catalogNamespace,
			"labels": map[string]any{"catalog": catalog, "catalog-namespace": catalogNamespace},
		},
		"status": map[string]any{"channels": chs},
	}}
}

func TestPackageBundlesMergesChannels(t *testing.T) {
	pm := packageManifest("op", "redhat-operators", "openshift-marketplace", map[string][]string{
		"fast":   {"2.0", "1.1"},
		"stable": {"1.1", "1.0"},
	})
	want := []Bundle{
		{Name: "2.0", Version: "2.0", Channels: []string{"fast"}},
		{Name: "1.1", Version: "1.1", Channels: []string{"fast", "stable"}},
		{Name: "1.0", Version: "1.0", Channels: []string{"stable"}},
	}
	if got := packageBundles(pm.Object); !reflect.DeepEqual(got, want) {
		t.Errorf("packageBundles() = %+v, want %+v", got, want)
	}
}

func TestPackageBundlesRealPackageManifest(t *testing.T) {
	pm := loadObject(t, "testdata/web-terminal-packagemanifest.json")
	got := packageBundles(pm.Object)
	if len(got) != 54 {
		t.Fatalf("got %d bundles, want 54", len(got))
	}
	want := Bundle{Name: "web-terminal.v1.17.2", Version: "1.17.2", Channels: []string{"fast"}}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("first bundle = %+v, want %+v", got[0], want)
	}
}

func TestCatalogBundlesOnlyFromSelectedCatalog(t *testing.T) {
	dc := newFakeDynamicClient(
		loadObject(t, "testdata/web-terminal-packagemanifest.json"),
		// Another catalog in the same namespace.
		packageManifest("other-op", "community-operators", "openshift-marketplace", map[string][]string{"stable": {"9.9"}}),
		// A same-named catalog and package in another namespace.
		packageManifest("web-terminal", "redhat-operators", "mirror", map[string][]string{"stable": {"0.1"}}),
	)
	got, err := catalogBundles(context.Background(), dc, redhatOperators)
	if err != nil {
		t.Fatalf("catalogBundles: %v", err)
	}
	if len(got) != 1 || len(got["web-terminal"]) != 54 {
		t.Errorf("got packages %v with %d web-terminal bundles; want only web-terminal with 54", keys(got), len(got["web-terminal"]))
	}
}

func TestCatalogBundlesEmptyCatalog(t *testing.T) {
	got, err := catalogBundles(context.Background(), newFakeDynamicClient(), redhatOperators)
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want no packages and no error", got, err)
	}
}

func TestCatalogAddress(t *testing.T) {
	tests := []struct {
		name    string
		edit    func(cs, svc *unstructured.Unstructured)
		noSvc   bool
		noCS    bool
		want    string
		wantErr bool
	}{
		{name: "registry service cluster IP", want: "172.30.198.36:50051"},
		{
			name: "spec.address used as-is",
			edit: func(cs, _ *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(cs.Object, "my-registry.example.com:50051", "spec", "address")
			},
			noSvc: true,
			want:  "my-registry.example.com:50051",
		},
		{
			name: "no registry service in status",
			edit: func(cs, _ *unstructured.Unstructured) {
				unstructured.RemoveNestedField(cs.Object, "status", "registryService")
			},
			wantErr: true,
		},
		{
			name: "connection not ready",
			edit: func(cs, _ *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(cs.Object, "TRANSIENT_FAILURE", "status", "connectionState", "lastObservedState")
			},
			wantErr: true,
		},
		{
			name: "no connection state",
			edit: func(cs, _ *unstructured.Unstructured) {
				unstructured.RemoveNestedField(cs.Object, "status", "connectionState")
			},
			wantErr: true,
		},
		{name: "service missing", noSvc: true, wantErr: true},
		{
			name: "service without cluster IP",
			edit: func(_, svc *unstructured.Unstructured) {
				unstructured.RemoveNestedField(svc.Object, "spec", "clusterIP")
			},
			wantErr: true,
		},
		{name: "catalog source missing", noCS: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cs := loadObject(t, "testdata/redhat-operators-catalogsource.json")
			svc := loadObject(t, "testdata/redhat-operators-service.json")
			if tt.edit != nil {
				tt.edit(cs, svc)
			}
			var objs []runtime.Object
			if !tt.noCS {
				objs = append(objs, cs)
			}
			if !tt.noSvc {
				objs = append(objs, svc)
			}
			got, err := catalogAddress(context.Background(), newFakeDynamicClient(objs...), redhatOperators)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("catalogAddress() = %q, %v; want %q, error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

// redhatOperatorsObjects are the cluster objects captured for the redhat-operators catalog: CatalogSource, Service
// and the web-terminal PackageManifest.
func redhatOperatorsObjects(t *testing.T) []runtime.Object {
	return []runtime.Object{
		loadObject(t, "testdata/redhat-operators-catalogsource.json"),
		loadObject(t, "testdata/redhat-operators-service.json"),
		loadObject(t, "testdata/web-terminal-packagemanifest.json"),
	}
}

// newTestQuerier returns a querier over objs whose gRPC connections all go to an in-memory server with opts.
func newTestQuerier(t *testing.T, objs []runtime.Object, opts ...grpc.ServerOption) *OLMv0Querier {
	q := NewOLMv0Querier(newFakeDynamicClient(objs...))
	q.newConn = serveRegistry(t, opts...)
	return q
}

func TestOLMv0QuerierQuery(t *testing.T) {
	f := &fakeRegistry{blobs: []*structpb.Struct{loadLifecycleBlob(t, "testdata/web-terminal-lifecycle.json")}}
	q := newTestQuerier(t, redhatOperatorsObjects(t), fakeRegistryOptions(f)...)

	data, err := q.Query(context.Background(), sampleCatalogs, []string{"web-terminal", "not-in-catalog"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(data.Catalogs) != 1 || data.Catalogs[0].Catalog != redhatOperators || data.Catalogs[0].Error != "" {
		t.Fatalf("catalogs = %+v", data.Catalogs)
	}
	pkgs := data.Catalogs[0].Packages
	if len(pkgs) != 1 {
		t.Fatalf("got %d packages, want only web-terminal", len(pkgs))
	}
	wt := pkgs["web-terminal"]
	if len(wt.Bundles) != 54 || wt.Error != "" || wt.Lifecycle == nil || wt.Lifecycle.Package != "web-terminal" || len(wt.Lifecycle.Versions) != 15 {
		t.Errorf("web-terminal = %d bundles, error %q, lifecycle %+v", len(wt.Bundles), wt.Error, wt.Lifecycle)
	}

	// The real data only lists OpenShift 4.22 for 1.17, so a 5.x target is unsupported.
	tests := []struct{ target, compatibility string }{
		{"5.1.0", CompatibilityUnsupported},
		{"4.22.3", CompatibilitySupported},
	}
	for _, tt := range tests {
		lc := BuildLifecycle("1.17.2", tt.target, "web-terminal", sampleCatalogs, data, testNow)
		if lc.Status != "Maintenance support" || lc.Compatibility != tt.compatibility || len(lc.Phases) != 3 {
			t.Errorf("target %s: lifecycle = %+v; want Maintenance support, %s, 3 phases", tt.target, lc, tt.compatibility)
		}
	}
}

func TestOLMv0QuerierNoLifecycleData(t *testing.T) {
	q := newTestQuerier(t, redhatOperatorsObjects(t), fakeRegistryOptions(&fakeRegistry{})...)
	data, _ := q.Query(context.Background(), sampleCatalogs, []string{"web-terminal"})
	wt := data.Catalogs[0].Packages["web-terminal"]
	if wt.Lifecycle != nil || wt.Error != "" || len(wt.Bundles) != 54 {
		t.Errorf("web-terminal = %+v; want bundles, no lifecycle, no error", wt)
	}
}

// An older catalog has no ExperimentalRegistry service: bundles are kept and the package reports the error.
func TestOLMv0QuerierOlderCatalog(t *testing.T) {
	q := newTestQuerier(t, redhatOperatorsObjects(t))
	data, _ := q.Query(context.Background(), sampleCatalogs, []string{"web-terminal"})
	wt := data.Catalogs[0].Packages["web-terminal"]
	if wt.Error != "catalog does not support lifecycle queries" || wt.Lifecycle != nil || len(wt.Bundles) != 54 {
		t.Errorf("web-terminal = error %q, lifecycle %v, %d bundles", wt.Error, wt.Lifecycle, len(wt.Bundles))
	}
}

// A catalog whose registry server refuses connections fails alone; it uses the real plaintext connection.
func TestOLMv0QuerierUnreachableCatalog(t *testing.T) {
	objs := redhatOperatorsObjects(t)
	_ = unstructured.SetNestedField(objs[0].(*unstructured.Unstructured).Object, "127.0.0.1:1", "spec", "address")
	q := NewOLMv0Querier(newFakeDynamicClient(objs...))

	data, err := q.Query(context.Background(), sampleCatalogs, []string{"web-terminal"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	c := data.Catalogs[0]
	if c.Error == "" || c.Packages != nil {
		t.Errorf("catalog = %+v; want an error and no packages", c)
	}
}

// A catalog OLM cannot reach has no PackageManifests; it must be reported as failed, not as serving no packages.
func TestOLMv0QuerierCatalogNotReady(t *testing.T) {
	cs := loadObject(t, "testdata/redhat-operators-catalogsource.json")
	_ = unstructured.SetNestedField(cs.Object, "TRANSIENT_FAILURE", "status", "connectionState", "lastObservedState")
	q := newTestQuerier(t, []runtime.Object{cs, loadObject(t, "testdata/redhat-operators-service.json")})

	data, _ := q.Query(context.Background(), sampleCatalogs, []string{"web-terminal"})
	c := data.Catalogs[0]
	want := `catalog source openshift-marketplace/redhat-operators is not ready (state "TRANSIENT_FAILURE")`
	if c.Error != want || c.Packages != nil {
		t.Errorf("catalog = %+v; want error %q and no packages", c, want)
	}
}

// A catalog without a CatalogSource is reported, and the next catalog is still queried.
func TestOLMv0QuerierMissingCatalogSource(t *testing.T) {
	f := &fakeRegistry{blobs: []*structpb.Struct{loadLifecycleBlob(t, "testdata/web-terminal-lifecycle.json")}}
	q := newTestQuerier(t, redhatOperatorsObjects(t), fakeRegistryOptions(f)...)
	gone := CatalogSourceInfo{Name: "gone", Namespace: "openshift-marketplace"}

	data, _ := q.Query(context.Background(), []CatalogSourceInfo{gone, redhatOperators}, []string{"web-terminal"})
	if len(data.Catalogs) != 2 {
		t.Fatalf("got %d catalogs, want 2", len(data.Catalogs))
	}
	if data.Catalogs[0].Catalog != gone || data.Catalogs[0].Error == "" {
		t.Errorf("first catalog = %+v; want gone with an error", data.Catalogs[0])
	}
	if data.Catalogs[1].Error != "" || data.Catalogs[1].Packages["web-terminal"].Lifecycle == nil {
		t.Errorf("second catalog = %+v; want web-terminal lifecycle", data.Catalogs[1])
	}
}

// Three catalogs whose registry servers stall take about one catalog timeout, and results keep the requested order.
func TestOLMv0QuerierQueriesCatalogsInParallel(t *testing.T) {
	objs := []runtime.Object{loadObject(t, "testdata/redhat-operators-service.json")}
	var catalogs []CatalogSourceInfo
	for _, ns := range []string{"ns-a", "ns-b", "ns-c"} {
		cs := loadObject(t, "testdata/redhat-operators-catalogsource.json")
		cs.SetNamespace(ns)
		objs = append(objs, cs, packageManifest("web-terminal", cs.GetName(), ns, map[string][]string{"fast": {"1.0.0"}}))
		catalogs = append(catalogs, CatalogSourceInfo{Name: cs.GetName(), Namespace: ns})
	}
	stall := grpc.UnknownServiceHandler(func(_ any, s grpc.ServerStream) error {
		<-s.Context().Done()
		return s.Context().Err()
	})
	q := newTestQuerier(t, objs, stall)

	defer func(d time.Duration) { catalogQueryTimeout = d }(catalogQueryTimeout)
	catalogQueryTimeout = 300 * time.Millisecond
	start := time.Now()
	data, err := q.Query(context.Background(), catalogs, []string{"web-terminal"})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*catalogQueryTimeout {
		t.Errorf("3 stalled catalogs took %s, want about one catalog timeout (%s)", elapsed, catalogQueryTimeout)
	}
	if len(data.Catalogs) != len(catalogs) {
		t.Fatalf("got %d results, want %d: %+v", len(data.Catalogs), len(catalogs), data.Catalogs)
	}
	for i, c := range data.Catalogs {
		if c.Catalog != catalogs[i] || c.Error == "" {
			t.Errorf("result %d = %+v, want catalog %v with an error", i, c, catalogs[i])
		}
	}
}

func keys(m map[string][]Bundle) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
