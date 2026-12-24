package readiness

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	clienttesting "k8s.io/client-go/testing"
)

// v1LifecycleCheck returns a check whose OLMv1 lifecycle data comes from q, at testNow, without OLMv0 lifecycle data.
func v1LifecycleCheck(q *fakeQuerier) *OLMOperatorLifecycleCheck {
	return &OLMOperatorLifecycleCheck{
		newV1Querier: func(dynamic.Interface) OLMCatalogQuerier { return q },
		now:          func() time.Time { return testNow },
	}
}

// exampleClusterExtension is a ClusterExtension with example-operator 1.1.0 installed and the given Progressing reason
// ("" for no Progressing condition).
func exampleClusterExtension(progressing string) *unstructured.Unstructured {
	conds := []any{map[string]any{"type": "Installed", "status": "True", "reason": "Succeeded"}}
	if progressing != "" {
		conds = append(conds, map[string]any{"type": "Progressing", "status": "True", "reason": progressing})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "olm.operatorframework.io/v1", "kind": "ClusterExtension",
		"metadata": map[string]any{"name": "example"},
		"spec": map[string]any{
			"namespace": "example-ns",
			"source": map[string]any{"sourceType": "Catalog", "catalog": map[string]any{
				"packageName": "example-operator", "channels": []any{"stable", "fast"}, "version": "1.1.x",
			}},
		},
		"status": map[string]any{
			"install":    map[string]any{"bundle": map[string]any{"name": "example-operator-v1.1.0", "version": "1.1.0"}},
			"conditions": conds,
		},
	}}
}

// clusterCatalogData is the OTA-2191 sample data, served by the redhat ClusterCatalog.
func clusterCatalogData() CatalogData {
	data := sampleCatalogData()
	data.Catalogs[0].Catalog = redhatClusterCatalog
	return data
}

// runV1Check runs the check and returns the operator entries, the summary and the whole result.
func runV1Check(t *testing.T, check *OLMOperatorLifecycleCheck, dc dynamic.Interface) ([]map[string]any, map[string]any, map[string]any) {
	t.Helper()
	result, err := check.Run(context.Background(), dc, "5.0.0", "5.0.3")
	if err != nil {
		t.Fatal(err)
	}
	return result["operators"].([]map[string]any), result["summary"].(map[string]any), result
}

func TestOLMv1OperatorEntry(t *testing.T) {
	q := &fakeQuerier{data: clusterCatalogData()}
	objs := []runtime.Object{exampleClusterExtension("Succeeded"), loadObject(t, "testdata/redhat-operators-clustercatalog.json"), myMirrorClusterCatalog(t)}

	ops, summary, _ := runV1Check(t, v1LifecycleCheck(q), newFakeDynamicClient(objs...))

	if want := []CatalogSourceInfo{myMirrorCatalog, redhatClusterCatalog}; !reflect.DeepEqual(q.catalogs, want) {
		t.Errorf("queried catalogs %+v, want %+v (all catalogs, by priority)", q.catalogs, want)
	}
	if len(ops) != 1 {
		t.Fatalf("got %d operators, want 1", len(ops))
	}
	lc := ops[0]["lifecycle"].(*Lifecycle)
	delete(ops[0], "lifecycle")
	want := map[string]any{
		"olm_version": "v1", "name": "example", "namespace": "example-ns", "package": "example-operator",
		"v1_source_selector": "", "v1_channel_constraint": "stable,fast", "v1_semver_constraint": "1.1.x",
		"state": "Succeeded", "installed_bundle": "example-operator-v1.1.0", "installed_version": "1.1.0",
		"pending_upgrade": false, "compatible_with_current": true, "compatible_with_target": true,
	}
	if !reflect.DeepEqual(ops[0], want) {
		t.Errorf("entry = %v\nwant    %v", ops[0], want)
	}
	if lc.Status != "Full Support" || lc.Compatibility != CompatibilitySupported || len(lc.AvailableVersions) != 1 {
		t.Errorf("lifecycle = %+v; want Full Support, supported, the redhat catalog (the only one with data) in available versions", lc)
	}
	wantSummary := map[string]any{"total_operators_v1": 1, "pending_upgrades_v1": 0, "incompatible_with_target_v1": 0,
		"operators_checked_v1": 1, "lifecycle_unavailable_v1": 0}
	for k, v := range wantSummary {
		if summary[k] != v {
			t.Errorf("summary[%s] = %v, want %v", k, summary[k], v)
		}
	}
}

// The catalog selector limits the catalogs queried and listed, and is reported.
func TestOLMv1OperatorSelector(t *testing.T) {
	ce := exampleClusterExtension("Succeeded")
	_ = unstructured.SetNestedStringMap(ce.Object, map[string]string{catalogNameLabel: "openshift-redhat-operators"},
		"spec", "source", "catalog", "selector", "matchLabels")
	q := &fakeQuerier{data: clusterCatalogData()}
	objs := []runtime.Object{ce, loadObject(t, "testdata/redhat-operators-clustercatalog.json"), myMirrorClusterCatalog(t)}

	ops, _, _ := runV1Check(t, v1LifecycleCheck(q), newFakeDynamicClient(objs...))

	if want := []CatalogSourceInfo{redhatClusterCatalog}; !reflect.DeepEqual(q.catalogs, want) {
		t.Errorf("queried catalogs %+v, want %+v", q.catalogs, want)
	}
	if got := ops[0]["v1_source_selector"]; got != catalogNameLabel+"=openshift-redhat-operators" {
		t.Errorf("v1_source_selector = %v", got)
	}
	if lc := ops[0]["lifecycle"].(*Lifecycle); len(lc.AvailableVersions) != 1 {
		t.Errorf("available versions %+v, want only the selected catalog", lc.AvailableVersions)
	}
}

func TestOLMv1OperatorPendingUpgrade(t *testing.T) {
	tests := []struct {
		progressing string
		want        bool
	}{
		{"Succeeded", false},
		{"Retrying", true},
		{"Blocked", true},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.progressing, func(t *testing.T) {
			dc := newFakeDynamicClient(exampleClusterExtension(tt.progressing))
			ops, summary, _ := runV1Check(t, v1LifecycleCheck(&fakeQuerier{}), dc)
			want := 0
			if tt.want {
				want = 1
			}
			if ops[0]["pending_upgrade"] != tt.want || summary["pending_upgrades_v1"] != want {
				t.Errorf("pending_upgrade = %v, pending_upgrades_v1 = %v; want %v, %d", ops[0]["pending_upgrade"], summary["pending_upgrades_v1"], tt.want, want)
			}
		})
	}
}

func TestOLMv1OperatorCompatibility(t *testing.T) {
	tests := []struct {
		name, current, target   string
		wantCurrent, wantTarget any
		incompatible            int
	}{
		{name: "supported", current: "5.0.0", target: "5.0.3", wantCurrent: true, wantTarget: true},
		{name: "target not listed", current: "5.0.0", target: "5.1.0", wantCurrent: true, wantTarget: false, incompatible: 1},
		{name: "unknown target", current: "5.0.0", target: "", wantCurrent: true, wantTarget: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := []runtime.Object{exampleClusterExtension("Succeeded"), loadObject(t, "testdata/redhat-operators-clustercatalog.json")}
			result, err := v1LifecycleCheck(&fakeQuerier{data: clusterCatalogData()}).Run(context.Background(), newFakeDynamicClient(objs...), tt.current, tt.target)
			if err != nil {
				t.Fatal(err)
			}
			e := result["operators"].([]map[string]any)[0]
			summary := result["summary"].(map[string]any)
			if e["compatible_with_current"] != tt.wantCurrent || e["compatible_with_target"] != tt.wantTarget || summary["incompatible_with_target_v1"] != tt.incompatible {
				t.Errorf("current %v, target %v, incompatible %v; want %v, %v, %d",
					e["compatible_with_current"], e["compatible_with_target"], summary["incompatible_with_target_v1"], tt.wantCurrent, tt.wantTarget, tt.incompatible)
			}
		})
	}
}

// A ClusterExtension list failure (for example, forbidden) is a section error; OLMv0 entries are kept.
func TestOLMv1ListErrorKeepsV0Entries(t *testing.T) {
	check := lifecycleCheck(&fakeQuerier{data: sampleCatalogData()})
	check.newV1Querier = func(dynamic.Interface) OLMCatalogQuerier { return &fakeQuerier{} }
	dc := newFakeDynamicClient(exampleSubscription("openshift-operators", "redhat-operators", "openshift-marketplace")...)
	dc.PrependReactor("list", "clusterextensions", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})

	ops, summary, result := runV1Check(t, check, dc)

	if len(ops) != 1 || ops[0]["olm_version"] != "v0" || ops[0]["lifecycle"] == nil {
		t.Errorf("operators = %v, want the v0 entry with its lifecycle", ops)
	}
	if summary["total_operators_v1"] != 0 {
		t.Errorf("total_operators_v1 = %v, want 0", summary["total_operators_v1"])
	}
	errs, _ := result["errors"].([]map[string]any)
	if len(errs) != 1 || errs[0]["section"] != "clusterextensions" {
		t.Errorf("errors = %v, want one clusterextensions section error", errs)
	}
}

// slowQuerier answers after a delay, like a catalog at its timeout.
type slowQuerier struct{ delay time.Duration }

func (s slowQuerier) Query(_ context.Context, catalogs []CatalogSourceInfo, _ []string) (CatalogData, error) {
	time.Sleep(s.delay)
	return CatalogData{}, nil
}

// OLMv0 lifecycle data and OLMv1 operators are collected concurrently, so slow catalogs of both cost one delay.
func TestOLMLifecycleQueriesV0AndV1Concurrently(t *testing.T) {
	const delay = 300 * time.Millisecond
	check := &OLMOperatorLifecycleCheck{
		newV0Querier: func(dynamic.Interface) OLMCatalogQuerier { return slowQuerier{delay} },
		newV1Querier: func(dynamic.Interface) OLMCatalogQuerier { return slowQuerier{delay} },
		now:          func() time.Time { return testNow },
	}
	objs := append(exampleSubscription("openshift-operators", "redhat-operators", "openshift-marketplace"), exampleClusterExtension("Succeeded"))

	start := time.Now()
	ops, _, _ := runV1Check(t, check, newFakeDynamicClient(objs...))
	if elapsed := time.Since(start); elapsed > delay*3/2 {
		t.Errorf("took %s, want about one querier delay (%s)", elapsed, delay)
	}
	if len(ops) != 2 {
		t.Errorf("got %d operators, want the v0 and v1 entries", len(ops))
	}
}

// Without the ClusterExtension API (the OLMv1 capability disabled) there are no OLMv1 operators and no error.
func TestOLMv1NotInstalled(t *testing.T) {
	check := lifecycleCheck(&fakeQuerier{data: sampleCatalogData()})
	check.newV1Querier = func(dynamic.Interface) OLMCatalogQuerier { return &fakeQuerier{} }
	dc := newFakeDynamicClient(exampleSubscription("openshift-operators", "redhat-operators", "openshift-marketplace")...)
	dc.PrependReactor("list", "clusterextensions", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(GVRClusterExtension.GroupResource(), "")
	})

	ops, summary, result := runV1Check(t, check, dc)

	if len(ops) != 1 || summary["total_operators_v1"] != 0 {
		t.Errorf("operators = %v, total_operators_v1 = %v; want only the v0 entry and 0", ops, summary["total_operators_v1"])
	}
	if errs, ok := result["errors"]; ok {
		t.Errorf("errors = %v, want none", errs)
	}
}

// Without the Subscription API (the OLMv0 capability disabled) OLMv1 operators are still reported, with no errors.
func TestOLMv0NotInstalledKeepsV1Entries(t *testing.T) {
	dc := newFakeDynamicClient(exampleClusterExtension("Succeeded"))
	for _, resource := range []string{"subscriptions", "clusterserviceversions", "packagemanifests"} {
		gr := GVRSubscription.GroupResource()
		dc.PrependReactor("list", resource, func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewNotFound(gr, "")
		})
	}

	ops, summary, result := runV1Check(t, v1LifecycleCheck(&fakeQuerier{}), dc)

	if len(ops) != 1 || ops[0]["olm_version"] != "v1" || summary["total_operators"] != 0 {
		t.Errorf("operators = %v, total_operators = %v; want only the v1 entry and 0", ops, summary["total_operators"])
	}
	if errs, ok := result["errors"]; ok {
		t.Errorf("errors = %v, want none", errs)
	}
}

// Another Subscription list failure is a section error; OLMv1 operators are still reported.
func TestSubscriptionListErrorKeepsV1Entries(t *testing.T) {
	dc := newFakeDynamicClient(exampleClusterExtension("Succeeded"))
	dc.PrependReactor("list", "subscriptions", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})

	ops, _, result := runV1Check(t, v1LifecycleCheck(&fakeQuerier{}), dc)

	if len(ops) != 1 || ops[0]["olm_version"] != "v1" {
		t.Errorf("operators = %v, want the v1 entry", ops)
	}
	errs, _ := result["errors"].([]map[string]any)
	if len(errs) != 1 || errs[0]["section"] != "subscriptions" {
		t.Errorf("errors = %v, want one subscriptions section error", errs)
	}
}
