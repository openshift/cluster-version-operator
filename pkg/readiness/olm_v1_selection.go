package readiness

import (
	"cmp"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
)

// ClusterExtensionCatalogs returns the ClusterCatalogs a ClusterExtension can install from, in preference order:
// the catalogs matching spec.source.catalog.selector (all catalogs when it is unset), highest spec.priority first,
// ties broken by name. Catalogs with spec.availabilityMode Unavailable are left out, as OLM does not resolve from them.
// Pass the result to OLMCatalogQuerier.Query and BuildLifecycle.
func ClusterExtensionCatalogs(ce *unstructured.Unstructured, clusterCatalogs []unstructured.Unstructured) ([]CatalogSourceInfo, error) {
	selector, err := catalogSelector(ce)
	if err != nil {
		return nil, err
	}
	var out []CatalogSourceInfo
	for _, cc := range clusterCatalogs {
		if NestedString(cc.Object, "spec", "availabilityMode") == "Unavailable" {
			continue
		}
		if selector.Matches(labels.Set(cc.GetLabels())) {
			out = append(out, CatalogSourceInfo{Name: cc.GetName(), Priority: int(NestedInt64(cc.Object, "spec", "priority"))})
		}
	}
	slices.SortStableFunc(out, func(a, b CatalogSourceInfo) int {
		return cmp.Or(cmp.Compare(b.Priority, a.Priority), cmp.Compare(a.Name, b.Name))
	})
	return out, nil
}

// catalogSelector returns the ClusterExtension's catalog selector; an unset selector matches every catalog.
func catalogSelector(ce *unstructured.Unstructured) (labels.Selector, error) {
	raw := NestedMap(ce.Object, "spec", "source", "catalog", "selector")
	if raw == nil {
		return labels.Everything(), nil
	}
	ls := &metav1.LabelSelector{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, ls); err != nil {
		return nil, err
	}
	return metav1.LabelSelectorAsSelector(ls)
}
