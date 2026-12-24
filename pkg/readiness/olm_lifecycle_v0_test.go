package readiness

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	clienttesting "k8s.io/client-go/testing"
)

// fakeQuerier records the query it receives and returns canned data.
type fakeQuerier struct {
	data     CatalogData
	catalogs []CatalogSourceInfo
	packages []string
}

func (f *fakeQuerier) Query(_ context.Context, catalogs []CatalogSourceInfo, packages []string) (CatalogData, error) {
	f.catalogs, f.packages = catalogs, packages
	return f.data, nil
}

// lifecycleCheck returns a check whose OLMv0 lifecycle data comes from q, at testNow.
func lifecycleCheck(q *fakeQuerier) *OLMOperatorLifecycleCheck {
	return &OLMOperatorLifecycleCheck{
		newV0Querier: func(dynamic.Interface) OLMCatalogQuerier { return q },
		now:          func() time.Time { return testNow },
	}
}

// exampleSubscription is a Subscription to example-operator with version 1.1.0 installed, and its CSV.
func exampleSubscription(namespace, source, sourceNamespace string) []runtime.Object {
	return []runtime.Object{
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "operators.coreos.com/v1alpha1", "kind": "Subscription",
			"metadata": map[string]any{"name": "example-operator", "namespace": namespace},
			"spec": map[string]any{
				"name": "example-operator", "channel": "stable", "source": source, "sourceNamespace": sourceNamespace,
			},
			"status": map[string]any{"installedCSV": "example-operator-v1.1.0", "currentCSV": "example-operator-v1.1.0"},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "operators.coreos.com/v1alpha1", "kind": "ClusterServiceVersion",
			"metadata": map[string]any{"name": "example-operator-v1.1.0", "namespace": namespace},
			"spec":     map[string]any{"version": "1.1.0"},
		}},
	}
}

// runLifecycleCheck runs the check against objs and returns the first operator entry and the summary.
func runLifecycleCheck(t *testing.T, check *OLMOperatorLifecycleCheck, dc dynamic.Interface) (map[string]any, map[string]any, map[string]any) {
	t.Helper()
	result, err := check.Run(context.Background(), dc, "5.0.0", "5.0.3")
	if err != nil {
		t.Fatal(err)
	}
	ops := result["operators"].([]map[string]any)
	if len(ops) != 1 {
		t.Fatalf("got %d operators, want 1", len(ops))
	}
	return ops[0], result["summary"].(map[string]any), result
}

func TestOLMv0LifecycleMatchesSample(t *testing.T) {
	q := &fakeQuerier{data: sampleCatalogData()}
	objs := append(exampleSubscription("openshift-operators", "redhat-operators", "openshift-marketplace"),
		loadObject(t, "testdata/redhat-operators-catalogsource.json"))

	entry, summary, _ := runLifecycleCheck(t, lifecycleCheck(q), newFakeDynamicClient(objs...))

	if !reflect.DeepEqual(q.catalogs, sampleCatalogs) || !reflect.DeepEqual(q.packages, []string{"example-operator"}) {
		t.Errorf("queried catalogs %+v, packages %v; want %+v (priority from the CatalogSource), [example-operator]", q.catalogs, q.packages, sampleCatalogs)
	}
	if entry["olm_version"] != "v0" {
		t.Errorf("olm_version = %v, want v0", entry["olm_version"])
	}
	got, err := json.Marshal(entry["lifecycle"])
	if err != nil {
		t.Fatal(err)
	}
	var gotAny, wantAny any
	_ = json.Unmarshal(got, &gotAny)
	_ = json.Unmarshal([]byte(sampleLifecycleJSON), &wantAny)
	if !reflect.DeepEqual(gotAny, wantAny) {
		t.Errorf("lifecycle = %s\nwant %s", got, sampleLifecycleJSON)
	}
	if summary["operators_checked"] != 1 || summary["lifecycle_unavailable"] != 0 {
		t.Errorf("summary = %v, want operators_checked 1, lifecycle_unavailable 0", summary)
	}
}

func TestOLMv0LifecycleCounters(t *testing.T) {
	withPackage := func(p PackageData) CatalogData {
		return CatalogData{Catalogs: []CatalogResult{{Catalog: redhatOperators, Packages: map[string]PackageData{"example-operator": p}}}}
	}
	tests := []struct {
		name                 string
		data                 CatalogData
		checked, unavailable int
	}{
		{name: "lifecycle found", data: sampleCatalogData(), checked: 1},
		{name: "package without lifecycle data", data: withPackage(PackageData{}), checked: 1, unavailable: 1},
		{name: "package not in catalog", data: CatalogData{Catalogs: []CatalogResult{{Catalog: redhatOperators}}}, checked: 1, unavailable: 1},
		{name: "older catalog", data: withPackage(PackageData{Error: "catalog does not support lifecycle queries"}), unavailable: 1},
		{name: "catalog error", data: CatalogData{Catalogs: []CatalogResult{{Catalog: redhatOperators, Error: "not ready"}}}, unavailable: 1},
		{name: "only another catalog answered", data: CatalogData{Catalogs: []CatalogResult{{Catalog: CatalogSourceInfo{Name: "other", Namespace: "openshift-marketplace"}}}}, unavailable: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := exampleSubscription("openshift-operators", "redhat-operators", "openshift-marketplace")
			_, summary, _ := runLifecycleCheck(t, lifecycleCheck(&fakeQuerier{data: tt.data}), newFakeDynamicClient(objs...))
			if summary["operators_checked"] != tt.checked || summary["lifecycle_unavailable"] != tt.unavailable {
				t.Errorf("summary = %v, want operators_checked %d, lifecycle_unavailable %d", summary, tt.checked, tt.unavailable)
			}
		})
	}
}

// An operator is incompatible with the target if its lifecycle is unsupported there or its CSV's
// olm.maxOpenShiftVersion is below it, and it is counted once when both say so. The sample lifecycle lists only OCP 5.0.
func TestOLMv0LifecycleIncompatibleWithTarget(t *testing.T) {
	maxOCP50 := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "packages.operators.coreos.com/v1", "kind": "PackageManifest",
		"metadata": map[string]any{"name": "example-operator", "namespace": "openshift-marketplace"},
		"status": map[string]any{"channels": []any{map[string]any{
			"name":           "stable",
			"currentCSVDesc": map[string]any{"annotations": map[string]any{"olm.maxOpenShiftVersion": "5.0"}},
		}}},
	}}
	tests := []struct {
		name       string
		target     string
		maxOCP     bool
		wantCompat any
		wantCount  int
	}{
		{name: "lifecycle supported", target: "5.0.3", wantCompat: nil, wantCount: 0},
		{name: "lifecycle unsupported", target: "5.1.0", wantCompat: false, wantCount: 1},
		{name: "lifecycle unsupported and above maxOpenShiftVersion", target: "5.1.0", maxOCP: true, wantCompat: false, wantCount: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := exampleSubscription("openshift-operators", "redhat-operators", "openshift-marketplace")
			if tt.maxOCP {
				objs = append(objs, maxOCP50)
			}
			result, err := lifecycleCheck(&fakeQuerier{data: sampleCatalogData()}).Run(context.Background(), newFakeDynamicClient(objs...), "5.0.0", tt.target)
			if err != nil {
				t.Fatal(err)
			}
			entry := result["operators"].([]map[string]any)[0]
			summary := result["summary"].(map[string]any)
			if entry["compatible_with_target"] != tt.wantCompat || summary["incompatible_with_target"] != tt.wantCount {
				t.Errorf("compatible_with_target = %v, incompatible_with_target = %v; want %v, %d",
					entry["compatible_with_target"], summary["incompatible_with_target"], tt.wantCompat, tt.wantCount)
			}
		})
	}
}

// Two Subscriptions to the same package from different catalogs: each one reads only its own catalog, in one query.
func TestOLMv0LifecycleOwnCatalogOnly(t *testing.T) {
	mirror := CatalogSourceInfo{Name: "my-mirror", Namespace: "openshift-marketplace"}
	data := sampleCatalogData()
	data.Catalogs = append(data.Catalogs, CatalogResult{Catalog: mirror, Packages: map[string]PackageData{"example-operator": {}}})
	q := &fakeQuerier{data: data}
	objs := append(exampleSubscription("ns-a", "redhat-operators", "openshift-marketplace"),
		exampleSubscription("ns-b", "my-mirror", "openshift-marketplace")...)
	objs = append(objs, loadObject(t, "testdata/redhat-operators-catalogsource.json"))

	result, err := lifecycleCheck(q).Run(context.Background(), newFakeDynamicClient(objs...), "5.0.0", "5.0.3")
	if err != nil {
		t.Fatal(err)
	}

	if len(q.catalogs) != 2 || len(q.packages) != 1 {
		t.Errorf("queried catalogs %+v, packages %v; want both catalogs and one package", q.catalogs, q.packages)
	}
	for _, e := range result["operators"].([]map[string]any) {
		lc := e["lifecycle"].(*Lifecycle)
		wantStatus := map[string]string{"ns-a": "Full Support", "ns-b": ""}[e["namespace"].(string)]
		if lc.Status != wantStatus || len(lc.AvailableVersions) != 1 || lc.AvailableVersions[0].Catalog != e["source"] {
			t.Errorf("%s: status %q, available versions %+v; want status %q from catalog %s only", e["namespace"], lc.Status, lc.AvailableVersions, wantStatus, e["source"])
		}
	}
	summary := result["summary"].(map[string]any)
	if summary["operators_checked"] != 2 || summary["lifecycle_unavailable"] != 1 {
		t.Errorf("summary = %v, want operators_checked 2, lifecycle_unavailable 1", summary)
	}
}

// An empty sourceNamespace means the Subscription's own namespace.
func TestOLMv0LifecycleDefaultSourceNamespace(t *testing.T) {
	q := &fakeQuerier{}
	runLifecycleCheck(t, lifecycleCheck(q), newFakeDynamicClient(exampleSubscription("my-ns", "my-catalog", "")...))
	want := []CatalogSourceInfo{{Name: "my-catalog", Namespace: "my-ns"}}
	if !reflect.DeepEqual(q.catalogs, want) {
		t.Errorf("queried catalogs %+v, want %+v", q.catalogs, want)
	}
}

// A CatalogSource list failure is a section error; lifecycle data is still reported, with priority 0.
func TestOLMv0LifecycleCatalogSourceListError(t *testing.T) {
	q := &fakeQuerier{data: sampleCatalogData()}
	dc := newFakeDynamicClient(exampleSubscription("openshift-operators", "redhat-operators", "openshift-marketplace")...)
	dc.PrependReactor("list", "catalogsources", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})

	entry, _, result := runLifecycleCheck(t, lifecycleCheck(q), dc)

	if q.catalogs[0].Priority != 0 || entry["lifecycle"].(*Lifecycle).Status != "Full Support" {
		t.Errorf("catalog %+v, lifecycle %+v; want priority 0 and the lifecycle status", q.catalogs[0], entry["lifecycle"])
	}
	errs, _ := result["errors"].([]map[string]any)
	if len(errs) != 1 || errs[0]["section"] != "catalogsources" {
		t.Errorf("errors = %v, want one catalogsources section error", errs)
	}
}

func TestOLMOperatorLifecycleCheckZeroValueHasNoLifecycle(t *testing.T) {
	objs := exampleSubscription("openshift-operators", "redhat-operators", "openshift-marketplace")
	entry, summary, _ := runLifecycleCheck(t, &OLMOperatorLifecycleCheck{}, newFakeDynamicClient(objs...))
	if _, ok := entry["lifecycle"]; ok {
		t.Errorf("entry has a lifecycle block: %v", entry["lifecycle"])
	}
	if _, ok := summary["operators_checked"]; ok {
		t.Errorf("summary has lifecycle counters: %v", summary)
	}
}
