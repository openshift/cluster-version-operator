package readiness

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const catalogNameLabel = "olm.operatorframework.io/metadata.name"

// clusterCatalog returns a ClusterCatalog with the name label OLM sets on every catalog, plus any extra labels.
func clusterCatalog(name string, priority int64, extraLabels map[string]any) unstructured.Unstructured {
	labels := map[string]any{catalogNameLabel: name}
	for k, v := range extraLabels {
		labels[k] = v
	}
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "olm.operatorframework.io/v1",
		"kind":       "ClusterCatalog",
		"metadata":   map[string]any{"name": name, "labels": labels},
		"spec":       map[string]any{"priority": priority},
	}}
}

// unavailable sets spec.availabilityMode to Unavailable, which tells OLM not to resolve from the catalog.
func unavailable(cc unstructured.Unstructured) unstructured.Unstructured {
	_ = unstructured.SetNestedField(cc.Object, "Unavailable", "spec", "availabilityMode")
	return cc
}

// clusterExtension returns a ClusterExtension for pkg; selector is spec.source.catalog.selector, omitted when nil.
func clusterExtension(pkg string, selector map[string]any) *unstructured.Unstructured {
	catalog := map[string]any{"packageName": pkg}
	if selector != nil {
		catalog["selector"] = selector
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "olm.operatorframework.io/v1",
		"kind":       "ClusterExtension",
		"metadata":   map[string]any{"name": pkg},
		"spec":       map[string]any{"source": map[string]any{"sourceType": "Catalog", "catalog": catalog}},
	}}
}

func TestClusterExtensionCatalogs(t *testing.T) {
	catalogs := []unstructured.Unstructured{
		clusterCatalog("openshift-community-operators", -400, nil),
		clusterCatalog("openshift-redhat-operators", -100, map[string]any{"tier": "redhat"}),
		clusterCatalog("my-mirror", 0, map[string]any{"tier": "redhat"}),
		clusterCatalog("openshift-certified-operators", -200, nil),
		clusterCatalog("another-mirror", 0, nil),
		unavailable(clusterCatalog("disabled-mirror", 100, map[string]any{"tier": "redhat"})),
	}
	tests := []struct {
		name     string
		selector map[string]any
		want     []CatalogSourceInfo
	}{{
		name: "no selector: every available catalog, highest priority first, ties by name",
		want: []CatalogSourceInfo{
			{Name: "another-mirror", Priority: 0},
			{Name: "my-mirror", Priority: 0},
			{Name: "openshift-redhat-operators", Priority: -100},
			{Name: "openshift-certified-operators", Priority: -200},
			{Name: "openshift-community-operators", Priority: -400},
		},
	}, {
		name:     "matchLabels on the catalog name label",
		selector: map[string]any{"matchLabels": map[string]any{catalogNameLabel: "openshift-certified-operators"}},
		want:     []CatalogSourceInfo{{Name: "openshift-certified-operators", Priority: -200}},
	}, {
		name:     "matchLabels on a custom label",
		selector: map[string]any{"matchLabels": map[string]any{"tier": "redhat"}},
		want:     []CatalogSourceInfo{{Name: "my-mirror", Priority: 0}, {Name: "openshift-redhat-operators", Priority: -100}},
	}, {
		name: "matchExpressions NotIn",
		selector: map[string]any{"matchExpressions": []any{map[string]any{
			"key": catalogNameLabel, "operator": "NotIn", "values": []any{"openshift-community-operators", "another-mirror", "my-mirror"},
		}}},
		want: []CatalogSourceInfo{{Name: "openshift-redhat-operators", Priority: -100}, {Name: "openshift-certified-operators", Priority: -200}},
	}, {
		name:     "selector matching nothing",
		selector: map[string]any{"matchLabels": map[string]any{catalogNameLabel: "missing"}},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ClusterExtensionCatalogs(clusterExtension("web-terminal", tt.selector), catalogs)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("catalogs (-want +got):\n%s", diff)
			}
		})
	}
}

func TestClusterExtensionCatalogsInvalidSelector(t *testing.T) {
	selector := map[string]any{"matchExpressions": []any{map[string]any{"key": catalogNameLabel, "operator": "Bogus"}}}
	if _, err := ClusterExtensionCatalogs(clusterExtension("web-terminal", selector), nil); err == nil {
		t.Error("expected an error for an invalid selector")
	}
}
