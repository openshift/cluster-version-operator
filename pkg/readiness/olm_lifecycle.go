package readiness

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	semver "github.com/blang/semver/v4"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

const (
	ApprovalAutomatic     = "Automatic"
	ApprovalManual        = "Manual"
	PhaseRequiresApproval = "RequiresApproval"
)

// OLMOperatorLifecycleCheck collects lifecycle information for OLM-installed operators
// by correlating Subscriptions, ClusterServiceVersions, InstallPlans, and PackageManifests.
// This data supports the Operator Update Planner (OCPSTRAT-2618) by providing per-operator
// installed version, OCP compatibility, update policy, pending upgrades, and channel info.
// When the OLMv0 querier is set, each Subscription also gets a lifecycle block read from its catalog.
// When the OLMv1 querier is set, ClusterExtensions are reported too, with lifecycle blocks from their ClusterCatalogs.
// The zero value collects neither.
type OLMOperatorLifecycleCheck struct {
	newV0Querier func(dynamic.Interface) OLMCatalogQuerier
	newV1Querier func(dynamic.Interface) OLMCatalogQuerier
	now          func() time.Time
}

// NewOLMOperatorLifecycleCheck returns the check with lifecycle data read from the cluster's catalogs.
func NewOLMOperatorLifecycleCheck() *OLMOperatorLifecycleCheck {
	return &OLMOperatorLifecycleCheck{
		newV0Querier: func(dc dynamic.Interface) OLMCatalogQuerier { return NewOLMv0Querier(dc) },
		newV1Querier: func(dc dynamic.Interface) OLMCatalogQuerier { return NewOLMv1Querier(dc) },
		now:          time.Now,
	}
}

func (c *OLMOperatorLifecycleCheck) Name() string { return "olm_operator_lifecycle" }

func (c *OLMOperatorLifecycleCheck) Run(ctx context.Context, dc dynamic.Interface, current, target string) (map[string]any, error) {
	result := map[string]any{}
	var sectionErrors []map[string]any

	// Subscriptions are the anchor of the OLMv0 entries. Without the Subscription API (the OLMv0 capability disabled)
	// there are no OLMv0 operators; any other list failure is a section error, so OLMv1 operators are still reported.
	subs, err := ListResources(ctx, dc, GVRSubscription, "")
	if err != nil && !apierrors.IsNotFound(err) {
		SectionError(&sectionErrors, "subscriptions", err)
	}

	// Fetch CSVs and PackageManifests concurrently; both are independent. Not needed without Subscriptions.
	var (
		csvs         []unstructured.Unstructured
		pkgManifests []unstructured.Unstructured
		csvErr       error
		pkgErr       error
		fetchWG      sync.WaitGroup
	)
	if len(subs) > 0 {
		fetchWG.Add(2)
		go func() {
			defer fetchWG.Done()
			csvs, csvErr = ListResources(ctx, dc, GVRCSV, "")
		}()
		go func() {
			defer fetchWG.Done()
			pkgManifests, pkgErr = ListResources(ctx, dc, GVRPackageManifest, "")
		}()
		fetchWG.Wait()
	}

	if csvErr != nil {
		SectionError(&sectionErrors, "clusterserviceversions", csvErr)
	}
	if pkgErr != nil {
		SectionError(&sectionErrors, "packagemanifests", pkgErr)
	}

	csvIndex := indexByNamespacedName(csvs)
	pkgIndex := indexByNamespacedName(pkgManifests)

	// Parse current/target once to avoid repeated semver parsing per operator.
	parsedTarget, errTarget := semver.ParseTolerant(target)
	parsedCurrent, errCurrent := semver.ParseTolerant(current)
	hasTarget := errTarget == nil && target != ""
	hasCurrent := errCurrent == nil && current != ""

	operators := make([]map[string]any, 0, len(subs))
	incompatibleWithTarget := 0
	pendingUpgradeCount := 0
	manualApprovalCount := 0

	for _, sub := range subs {
		entry := map[string]any{
			"olm_version": "v0",
			"name":        sub.GetName(),
			"namespace":   sub.GetNamespace(),
		}

		entry["channel"] = NestedString(sub.Object, "spec", "channel")
		entry["source"] = NestedString(sub.Object, "spec", "source")
		entry["source_namespace"] = NestedString(sub.Object, "spec", "sourceNamespace")
		entry["package"] = NestedString(sub.Object, "spec", "name")

		approval := NestedString(sub.Object, "spec", "installPlanApproval")
		if approval == "" {
			approval = ApprovalAutomatic
		}
		entry["install_plan_approval"] = approval
		if approval == ApprovalManual {
			manualApprovalCount++
		}

		entry["state"] = NestedString(sub.Object, "status", "state")
		installedCSVName := NestedString(sub.Object, "status", "installedCSV")
		entry["installed_csv"] = installedCSVName
		currentCSVName := NestedString(sub.Object, "status", "currentCSV")

		if installedCSVName != "" {
			csvKey := sub.GetNamespace() + "/" + installedCSVName
			if csvObj, ok := csvIndex[csvKey]; ok {
				entry["installed_version"] = NestedString(csvObj, "spec", "version")
				entry["csv_phase"] = NestedString(csvObj, "status", "phase")
				entry["csv_display_name"] = NestedString(csvObj, "spec", "displayName")

				minKube := NestedString(csvObj, "spec", "minKubeVersion")
				if minKube != "" {
					entry["min_kube_version"] = minKube
				}
			}
		}

		pendingUpgrade := false
		if currentCSVName != "" && installedCSVName != "" && currentCSVName != installedCSVName {
			pendingUpgrade = true
			pendingUpgradeCount++
			entry["pending_csv"] = currentCSVName
			csvKey := sub.GetNamespace() + "/" + currentCSVName
			if csvObj, ok := csvIndex[csvKey]; ok {
				entry["pending_version"] = NestedString(csvObj, "spec", "version")
			}
		}
		entry["pending_upgrade"] = pendingUpgrade

		// Fetch the referenced InstallPlan directly instead of listing all.
		ipRef := NestedString(sub.Object, "status", "installPlanRef", "name")
		if ipRef != "" {
			ipObj, ipErr := GetNamespacedResource(ctx, dc, GVRInstallPlan, sub.GetNamespace(), ipRef)
			if ipErr == nil {
				ipApproved := NestedBool(ipObj.Object, "spec", "approved")
				ipPhase := NestedString(ipObj.Object, "status", "phase")
				if !ipApproved && ipPhase == PhaseRequiresApproval {
					entry["install_plan_awaiting_approval"] = true
				}
			}
		}

		pkgName := NestedString(sub.Object, "spec", "name")
		subChannel := NestedString(sub.Object, "spec", "channel")
		pkgNS := NestedString(sub.Object, "spec", "sourceNamespace")
		if pkgNS == "" {
			pkgNS = sub.GetNamespace()
		}
		if pm, ok := pkgIndex[pkgNS+"/"+pkgName]; ok {
			compat := extractOCPCompat(pm, subChannel)
			if compat != nil {
				entry["ocp_compat"] = compat

				maxOCP, _ := compat["max"].(string)
				if maxOCP != "" && hasTarget {
					parsedMax, err := semver.ParseTolerant(maxOCP)
					if err == nil {
						if parsedTarget.Compare(parsedMax) > 0 {
							entry["compatible_with_target"] = false
							incompatibleWithTarget++
						} else {
							entry["compatible_with_target"] = true
						}
					}
				}
				minOCP, _ := compat["min"].(string)
				if minOCP != "" && hasCurrent {
					parsedMin, err := semver.ParseTolerant(minOCP)
					if err == nil {
						entry["compatible_with_current"] = parsedCurrent.Compare(parsedMin) >= 0
					}
				}
			}

			channels := extractChannels(pm)
			if len(channels) > 0 {
				entry["available_channels"] = channels
			}
		}

		operators = append(operators, entry)
	}

	summary := map[string]any{
		"total_operators":          len(subs),
		"pending_upgrades":         pendingUpgradeCount,
		"manual_approval":          manualApprovalCount,
		"incompatible_with_target": incompatibleWithTarget,
	}
	// OLMv0 lifecycle data and OLMv1 operators are collected concurrently; each is bounded by its querier's catalog timeout.
	var (
		v0Counts lifecycleCounts
		v0Err    error
		v1       v1Operators
		wg       sync.WaitGroup
	)
	if c.newV0Querier != nil {
		wg.Go(func() { v0Counts, v0Err = c.addV0Lifecycle(ctx, dc, operators, target) })
	}
	if c.newV1Querier != nil {
		wg.Go(func() { v1 = c.collectV1Operators(ctx, dc, current, target) })
	}
	wg.Wait()
	if c.newV0Querier != nil {
		SectionError(&sectionErrors, "catalogsources", v0Err)
		summary["operators_checked"] = v0Counts.checked
		summary["lifecycle_unavailable"] = v0Counts.unavailable
		summary["incompatible_with_target"] = incompatibleWithTarget + v0Counts.incompatible
	}
	if c.newV1Querier != nil {
		operators = append(operators, v1.entries...)
		sectionErrors = append(sectionErrors, v1.errors...)
		summary["total_operators_v1"] = len(v1.entries)
		summary["pending_upgrades_v1"] = v1.pending
		summary["incompatible_with_target_v1"] = v1.incompatible
		summary["operators_checked_v1"] = v1.counts.checked
		summary["lifecycle_unavailable_v1"] = v1.counts.unavailable
	}

	result["operators"] = operators
	result["summary"] = summary

	if len(sectionErrors) > 0 {
		result["errors"] = sectionErrors
	}

	return result, nil
}

// indexByNamespacedName builds a lookup map keyed by "namespace/name".
func indexByNamespacedName(items []unstructured.Unstructured) map[string]map[string]interface{} {
	idx := make(map[string]map[string]interface{}, len(items))
	for _, item := range items {
		key := item.GetNamespace() + "/" + item.GetName()
		idx[key] = item.Object
	}
	return idx
}

// extractOCPCompat reads olm.maxOpenShiftVersion and olm.properties from a
// PackageManifest's channel entry to determine OCP version compatibility.
func extractOCPCompat(pm map[string]interface{}, channelName string) map[string]any {
	channels := NestedSlice(pm, "status", "channels")
	for _, ch := range channels {
		chMap, ok := ch.(map[string]interface{})
		if !ok {
			continue
		}
		if NestedString(chMap, "name") != channelName {
			continue
		}

		compat := map[string]any{}

		maxOCP := NestedString(chMap, "currentCSVDesc", "annotations", "olm.maxOpenShiftVersion")
		if maxOCP != "" {
			compat["max"] = maxOCP
		}

		props := NestedString(chMap, "currentCSVDesc", "annotations", "olm.properties")
		if props != "" {
			minOCP := parseMinOCPFromProperties(props)
			if minOCP != "" {
				compat["min"] = minOCP
			}
		}

		if len(compat) > 0 {
			return compat
		}
	}
	return nil
}

// olmProperty represents a single entry in the olm.properties JSON annotation.
type olmProperty struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

func parseMinOCPFromProperties(props string) string {
	var properties []olmProperty
	if err := json.Unmarshal([]byte(props), &properties); err != nil {
		return ""
	}
	for _, p := range properties {
		if p.Type == "olm.minOpenShiftVersion" {
			var v string
			if err := json.Unmarshal(p.Value, &v); err == nil {
				return v
			}
			return ""
		}
	}
	return ""
}

// extractChannels returns the list of channel names from a PackageManifest.
func extractChannels(pm map[string]interface{}) []string {
	channels := NestedSlice(pm, "status", "channels")
	names := make([]string, 0, len(channels))
	for _, ch := range channels {
		chMap, ok := ch.(map[string]interface{})
		if !ok {
			continue
		}
		name := NestedString(chMap, "name")
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}
