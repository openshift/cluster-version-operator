package readiness

import (
	"context"
	"slices"

	"k8s.io/client-go/dynamic"
)

// lifecycleCounts are the lifecycle summary counters of one OLM version. Incompatible counts only the OLMv0 operators
// found incompatible from lifecycle data and not already from olm.maxOpenShiftVersion.
type lifecycleCounts struct {
	checked, unavailable, incompatible int
}

// add counts one operator's lifecycle block.
func (n *lifecycleCounts) add(lc *Lifecycle, pkg string, catalogs []CatalogSourceInfo, data CatalogData) {
	if LifecycleChecked(pkg, catalogs, data) {
		n.checked++
	}
	if LifecycleUnavailable(lc) {
		n.unavailable++
	}
}

// addV0Lifecycle adds a lifecycle block to each Subscription entry, read only from the Subscription's own catalog.
// An entry whose lifecycle is unsupported on the target is marked incompatible with it, as with OLMv1.
// Every catalog is queried in one call. A failure to list CatalogSources only loses the catalog priorities; it is returned
// so the check can report it.
func (c *OLMOperatorLifecycleCheck) addV0Lifecycle(ctx context.Context, dc dynamic.Interface, entries []map[string]any, target string) (lifecycleCounts, error) {
	if len(entries) == 0 {
		return lifecycleCounts{}, nil
	}
	priorities, err := catalogSourcePriorities(ctx, dc)

	entryCatalogs := make([]CatalogSourceInfo, len(entries))
	var catalogs []CatalogSourceInfo
	var packages []string
	for i, e := range entries {
		entryCatalogs[i] = subscriptionCatalog(e, priorities)
		if !slices.Contains(catalogs, entryCatalogs[i]) {
			catalogs = append(catalogs, entryCatalogs[i])
		}
		if pkg, _ := e["package"].(string); !slices.Contains(packages, pkg) {
			packages = append(packages, pkg)
		}
	}

	data, _ := c.newV0Querier(dc).Query(ctx, catalogs, packages)
	now := c.now()
	var counts lifecycleCounts
	for i, e := range entries {
		pkg, _ := e["package"].(string)
		version, _ := e["installed_version"].(string)
		own := []CatalogSourceInfo{entryCatalogs[i]}
		lc := BuildLifecycle(version, target, pkg, own, data, now)
		e["lifecycle"] = lc
		counts.add(lc, pkg, own, data)
		if lc.Compatibility == CompatibilityUnsupported && e["compatible_with_target"] != false {
			e["compatible_with_target"] = false
			counts.incompatible++
		}
	}
	return counts, err
}

// catalogSourcePriorities returns each CatalogSource's spec.priority, keyed by "namespace/name".
func catalogSourcePriorities(ctx context.Context, dc dynamic.Interface) (map[string]int, error) {
	items, err := ListResources(ctx, dc, GVRCatalogSource, "")
	if err != nil {
		return nil, err
	}
	priorities := make(map[string]int, len(items))
	for _, cs := range items {
		priorities[cs.GetNamespace()+"/"+cs.GetName()] = int(NestedInt64(cs.Object, "spec", "priority"))
	}
	return priorities, nil
}

// subscriptionCatalog returns the catalog a Subscription entry installs from. An empty source namespace means the
// Subscription's own namespace, as in OLM.
func subscriptionCatalog(entry map[string]any, priorities map[string]int) CatalogSourceInfo {
	name, _ := entry["source"].(string)
	namespace, _ := entry["source_namespace"].(string)
	if namespace == "" {
		namespace, _ = entry["namespace"].(string)
	}
	return CatalogSourceInfo{Name: name, Namespace: namespace, Priority: priorities[namespace+"/"+name]}
}
