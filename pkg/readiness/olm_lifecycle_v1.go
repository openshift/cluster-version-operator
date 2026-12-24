package readiness

import (
	"context"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

// v1Operators are the OLMv1 entries of the check, with their summary counters and section errors.
type v1Operators struct {
	entries               []map[string]any
	pending, incompatible int
	counts                lifecycleCounts
	errors                []map[string]any
}

// collectV1Operators builds one entry per ClusterExtension, with a lifecycle block read from the ClusterCatalogs the
// extension can install from. Every catalog is queried in one call. Failures are section or entry errors, never fatal.
// A cluster without the ClusterExtension API (the OLMv1 capability disabled) simply has no OLMv1 operators.
func (c *OLMOperatorLifecycleCheck) collectV1Operators(ctx context.Context, dc dynamic.Interface, current, target string) v1Operators {
	var out v1Operators
	ces, err := ListResources(ctx, dc, GVRClusterExtension, "")
	if apierrors.IsNotFound(err) {
		return out
	}
	if err != nil {
		SectionError(&out.errors, "clusterextensions", err)
		return out
	}
	if len(ces) == 0 {
		return out
	}
	clusterCatalogs, err := ListResources(ctx, dc, GVRClusterCatalog, "")
	SectionError(&out.errors, "clustercatalogs", err)

	out.entries = make([]map[string]any, len(ces))
	ceCatalogs := make([][]CatalogSourceInfo, len(ces))
	var catalogs []CatalogSourceInfo
	var packages []string
	for i := range ces {
		out.entries[i] = clusterExtensionEntry(&ces[i])
		cats, err := ClusterExtensionCatalogs(&ces[i], clusterCatalogs)
		if err != nil {
			out.entries[i]["error"] = "invalid catalog selector: " + err.Error()
		}
		ceCatalogs[i] = cats
		for _, cat := range cats {
			if !slices.Contains(catalogs, cat) {
				catalogs = append(catalogs, cat)
			}
		}
		if pkg, _ := out.entries[i]["package"].(string); !slices.Contains(packages, pkg) {
			packages = append(packages, pkg)
		}
	}

	data, _ := c.newV1Querier(dc).Query(ctx, catalogs, packages)
	now := c.now()
	for i, e := range out.entries {
		pkg, _ := e["package"].(string)
		version, _ := e["installed_version"].(string)
		lc := BuildLifecycle(version, target, pkg, ceCatalogs[i], data, now)
		e["lifecycle"] = lc
		out.counts.add(lc, pkg, ceCatalogs[i], data)
		if v, ok := compatible(lc.Compatibility); ok {
			e["compatible_with_target"] = v
			if !v {
				out.incompatible++
			}
		}
		lv := installedLifecycleVersion(version, pkg, filterCatalogs(data, ceCatalogs[i]))
		if v, ok := compatible(targetCompatibility(lv, current)); ok {
			e["compatible_with_current"] = v
		}
		if pending, _ := e["pending_upgrade"].(bool); pending {
			out.pending++
		}
	}
	return out
}

// clusterExtensionEntry returns the status fields of a ClusterExtension entry. pending_upgrade means OLM has not
// reached the requested state yet (rolling out, retrying or blocked): Progressing stays True even when it is done.
func clusterExtensionEntry(ce *unstructured.Unstructured) map[string]any {
	conds := GetConditions(ce)
	progressing, hasProgressing := conds["Progressing"]
	channels, _, _ := unstructured.NestedStringSlice(ce.Object, "spec", "source", "catalog", "channels")
	selector := ""
	if s, err := catalogSelector(ce); err == nil {
		selector = s.String()
	}
	return map[string]any{
		"olm_version":           "v1",
		"name":                  ce.GetName(),
		"namespace":             NestedString(ce.Object, "spec", "namespace"),
		"package":               NestedString(ce.Object, "spec", "source", "catalog", "packageName"),
		"v1_source_selector":    selector,
		"v1_channel_constraint": strings.Join(channels, ","),
		"v1_semver_constraint":  NestedString(ce.Object, "spec", "source", "catalog", "version"),
		"state":                 conds["Installed"].Reason,
		"installed_bundle":      NestedString(ce.Object, "status", "install", "bundle", "name"),
		"installed_version":     NestedString(ce.Object, "status", "install", "bundle", "version"),
		"pending_upgrade":       hasProgressing && progressing.Reason != "Succeeded",
	}
}

// compatible maps a lifecycle compatibility to a boolean; unknown has no boolean.
func compatible(compatibility string) (bool, bool) {
	switch compatibility {
	case CompatibilitySupported:
		return true, true
	case CompatibilityUnsupported:
		return false, true
	}
	return false, false
}
