package readiness

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

var testNow = time.Date(2027, 3, 1, 15, 4, 5, 0, time.UTC)

func TestCurrentPhase(t *testing.T) {
	full := LifecyclePhase{Name: "Full Support", StartDate: "2026-11-17", EndDate: "2027-11-17"}
	tests := []struct {
		name   string
		phases []LifecyclePhase
		now    time.Time
		want   string
	}{
		{name: "single active", phases: []LifecyclePhase{full}, now: testNow, want: "Full Support"},
		{name: "start date is inclusive", phases: []LifecyclePhase{full}, now: time.Date(2026, 11, 17, 23, 0, 0, 0, time.UTC), want: "Full Support"},
		{name: "end date is inclusive", phases: []LifecyclePhase{full}, now: time.Date(2027, 11, 17, 0, 0, 0, 0, time.UTC), want: "Full Support"},
		{
			name: "overlap prefers latest start",
			phases: []LifecyclePhase{full,
				{Name: "Maintenance Support", StartDate: "2027-11-17"}},
			now:  time.Date(2027, 11, 17, 0, 0, 0, 0, time.UTC),
			want: "Maintenance Support",
		},
		{
			name: "same start prefers earliest end",
			phases: []LifecyclePhase{
				{Name: "Long", StartDate: "2027-01-01", EndDate: "2028-01-01"},
				{Name: "Short", StartDate: "2027-01-01", EndDate: "2027-06-01"}},
			now:  testNow,
			want: "Short",
		},
		{
			name: "non-UTC now uses the UTC date",
			phases: []LifecyclePhase{full,
				{Name: "Maintenance Support", StartDate: "2027-11-17"}},
			now:  time.Date(2027, 11, 17, 1, 0, 0, 0, time.FixedZone("UTC+5", 5*3600)),
			want: "Full Support",
		},
		{
			name: "empty-named phase still wins by latest start",
			phases: []LifecyclePhase{
				{Name: "", StartDate: "2027-01-01"},
				{Name: "Full", StartDate: "2026-01-01"}},
			now:  testNow,
			want: "",
		},
		{name: "open-ended start and end", phases: []LifecyclePhase{{Name: "Forever"}}, now: testNow, want: "Forever"},
		{name: "none active", phases: []LifecyclePhase{{Name: "Future", StartDate: "2030-01-01"}}, now: testNow, want: ""},
		{name: "unparsable date ignored", phases: []LifecyclePhase{{Name: "Bad", StartDate: "N/A"}}, now: testNow, want: ""},
		{name: "no phases", phases: nil, now: testNow, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := currentPhase(tt.phases, tt.now); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFindLifecycleVersion(t *testing.T) {
	lc := &LifecyclePackage{Versions: []LifecycleVersion{{Name: "1.0"}, {Name: "1.1"}}}
	tests := []struct {
		name    string
		lc      *LifecyclePackage
		version string
		want    string
	}{
		{name: "exact major.minor", lc: lc, version: "1.1", want: "1.1"},
		{name: "patch version", lc: lc, version: "1.1.3", want: "1.1"},
		{name: "prerelease version", lc: lc, version: "1.0.0-rc1", want: "1.0"},
		{name: "missing version", lc: lc, version: "2.0.0", want: ""},
		{name: "unparsable version", lc: lc, version: "latest", want: ""},
		{name: "nil lifecycle", lc: nil, version: "1.1.0", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findLifecycleVersion(tt.lc, tt.version)
			gotName := ""
			if got != nil {
				gotName = got.Name
			}
			if gotName != tt.want {
				t.Errorf("got %q, want %q", gotName, tt.want)
			}
		})
	}
}

func TestTargetCompatibility(t *testing.T) {
	v := &LifecycleVersion{PlatformCompatibility: []LifecyclePlatform{
		{Name: "kubernetes", Versions: []string{"1.35"}},
		{Name: "openshift", Versions: []string{"5.0", "5.1"}},
	}}
	tests := []struct {
		name   string
		v      *LifecycleVersion
		target string
		want   string
	}{
		{name: "target listed", v: v, target: "5.1.3", want: CompatibilitySupported},
		{name: "target not listed", v: v, target: "5.2.0", want: CompatibilityUnsupported},
		{name: "target in a later openshift entry", v: &LifecycleVersion{PlatformCompatibility: []LifecyclePlatform{{Name: "openshift", Versions: []string{"5.0"}}, {Name: "openshift", Versions: []string{"5.1"}}}}, target: "5.1.2", want: CompatibilitySupported},
		{name: "no openshift platform", v: &LifecycleVersion{PlatformCompatibility: []LifecyclePlatform{{Name: "kubernetes", Versions: []string{"1.35"}}}}, target: "5.1.0", want: CompatibilityUnknown},
		{name: "empty openshift versions", v: &LifecycleVersion{PlatformCompatibility: []LifecyclePlatform{{Name: "openshift"}}}, target: "5.1.0", want: CompatibilityUnknown},
		{name: "all openshift versions invalid", v: &LifecycleVersion{PlatformCompatibility: []LifecyclePlatform{{Name: "openshift", Versions: []string{"not-a-version"}}}}, target: "5.0.0", want: CompatibilityUnknown},
		{name: "invalid mixed with valid versions", v: &LifecycleVersion{PlatformCompatibility: []LifecyclePlatform{{Name: "openshift", Versions: []string{"garbage", "4.20"}}}}, target: "5.0.0", want: CompatibilityUnsupported},
		{name: "nil version", v: nil, target: "5.1.0", want: CompatibilityUnknown},
		{name: "empty target", v: v, target: "", want: CompatibilityUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := targetCompatibility(tt.v, tt.target); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAvailableVersions(t *testing.T) {
	lc := &LifecyclePackage{Versions: []LifecycleVersion{{
		Name:                  "1.1",
		Phases:                []LifecyclePhase{{Name: "Full Support", StartDate: "2026-11-17", EndDate: "2027-11-17"}},
		PlatformCompatibility: []LifecyclePlatform{{Name: "openshift", Versions: []string{"5.0"}}},
	}}}
	data := CatalogData{Catalogs: []CatalogResult{
		{
			Catalog: CatalogSourceInfo{Name: "redhat-operators", Namespace: "openshift-marketplace", Priority: -100},
			Packages: map[string]PackageData{"example-operator": {
				Lifecycle: lc,
				Bundles: []Bundle{
					{Name: "example-operator-v1.1.0", Version: "1.1.0", Channels: []string{"stable"}},
					{Name: "example-operator-v2.0.0", Version: "2.0.0"},
				},
			}},
		},
		{Catalog: CatalogSourceInfo{Name: "broken", Namespace: "openshift-marketplace"}, Error: "connection refused"},
		{Catalog: CatalogSourceInfo{Name: "other", Namespace: "openshift-marketplace"}, Packages: map[string]PackageData{"unrelated": {}}},
		{Catalog: CatalogSourceInfo{Name: "certified"}, Packages: map[string]PackageData{"example-operator": {Error: "unsupported endpoint"}}},
	}}

	got := availableVersions("example-operator", data)
	want := []AvailableCatalog{
		{
			Catalog: "redhat-operators", CatalogNamespace: "openshift-marketplace", CatalogPriority: -100,
			Versions: []AvailableVersion{
				{
					Version: "1.1.0", Name: "example-operator-v1.1.0", Channels: []string{"stable"},
					Phases:        []PhaseInfo{{Name: "Full Support", StartDate: "2026-11-17", EndDate: "2027-11-17"}},
					Compatibility: []CompatibilityInfo{{Name: "openshift", Versions: []string{"5.0"}}},
				},
				{Version: "2.0.0", Name: "example-operator-v2.0.0", Channels: []string{}, Error: "no lifecycle data for version 2.0.0"},
			},
		},
		{Catalog: "broken", CatalogNamespace: "openshift-marketplace", Error: "connection refused"},
		{Catalog: "certified", Error: "unsupported endpoint"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

// sampleLifecycleJSON is the OLMv0 lifecycle block from the OTA-2191 sample readiness JSON.
const sampleLifecycleJSON = `{
  "status": "Full Support",
  "compatibility": "supported",
  "phases": [{"name": "Full Support", "start_date": "2026-11-17", "end_date": "2027-11-17"}],
  "available_versions": [{
    "catalog": "redhat-operators",
    "catalog_namespace": "openshift-marketplace",
    "catalog_priority": -100,
    "versions": [{
      "version": "1.1.0",
      "name": "example-operator-v1.1.0",
      "channels": ["stable"],
      "phases": [{"name": "Full Support", "start_date": "2026-11-17", "end_date": "2027-11-17"}],
      "compatibility": [{"name": "openshift", "versions": ["5.0"]}]
    }]
  }]
}`

var (
	redhatOperators = CatalogSourceInfo{Name: "redhat-operators", Namespace: "openshift-marketplace", Priority: -100}
	sampleCatalogs  = []CatalogSourceInfo{redhatOperators}
)

func sampleCatalogData() CatalogData {
	return CatalogData{Catalogs: []CatalogResult{{
		Catalog: redhatOperators,
		Packages: map[string]PackageData{"example-operator": {
			Bundles: []Bundle{{Name: "example-operator-v1.1.0", Version: "1.1.0", Channels: []string{"stable"}}},
			Lifecycle: &LifecyclePackage{Schema: LifecycleSchema, Package: "example-operator", Versions: []LifecycleVersion{{
				Name:                  "1.1",
				Phases:                []LifecyclePhase{{Name: "Full Support", StartDate: "2026-11-17", EndDate: "2027-11-17"}},
				PlatformCompatibility: []LifecyclePlatform{{Name: "openshift", Versions: []string{"5.0"}}},
			}}},
		}},
	}}}
}

func TestBuildLifecycleMatchesSample(t *testing.T) {
	got, err := json.Marshal(BuildLifecycle("1.1.0", "5.0.3", "example-operator", sampleCatalogs, sampleCatalogData(), testNow))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var gotAny, wantAny any
	if err := json.Unmarshal(got, &gotAny); err != nil {
		t.Fatalf("unmarshal got: %v", err)
	}
	if err := json.Unmarshal([]byte(sampleLifecycleJSON), &wantAny); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	if !reflect.DeepEqual(gotAny, wantAny) {
		t.Errorf("got  %s\nwant %s", got, sampleLifecycleJSON)
	}
}

func TestBuildLifecycleMissingData(t *testing.T) {
	tests := []struct {
		name             string
		installedVersion string
		data             CatalogData
	}{
		{name: "no catalogs", installedVersion: "1.1.0", data: CatalogData{}},
		{name: "installed version not in lifecycle", installedVersion: "3.0.0", data: sampleCatalogData()},
		{name: "unparsable installed version", installedVersion: "", data: sampleCatalogData()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildLifecycle(tt.installedVersion, "5.0.0", "example-operator", sampleCatalogs, tt.data, testNow)
			if got.Status != "" || got.Compatibility != CompatibilityUnknown || len(got.Phases) != 0 {
				t.Errorf("got status=%q compatibility=%q phases=%v, want empty/unknown/none", got.Status, got.Compatibility, got.Phases)
			}
		})
	}
}

func TestLifecycleUnavailable(t *testing.T) {
	if !LifecycleUnavailable(nil) {
		t.Error("nil lifecycle should be unavailable")
	}
	if !LifecycleUnavailable(BuildLifecycle("3.0.0", "5.0.0", "example-operator", sampleCatalogs, sampleCatalogData(), testNow)) {
		t.Error("lifecycle without installed version data should be unavailable")
	}
	if LifecycleUnavailable(BuildLifecycle("1.1.0", "5.0.0", "example-operator", sampleCatalogs, sampleCatalogData(), testNow)) {
		t.Error("lifecycle with installed version data should be available")
	}
}

func TestBuildLifecycleIgnoresOtherCatalogs(t *testing.T) {
	custom := CatalogResult{
		Catalog: CatalogSourceInfo{Name: "custom-catalog", Namespace: "openshift-marketplace"},
		Packages: map[string]PackageData{"example-operator": {
			Bundles: []Bundle{{Name: "example-operator-v1.1.0", Version: "1.1.0"}},
			Lifecycle: &LifecyclePackage{Versions: []LifecycleVersion{{
				Name:                  "1.1",
				Phases:                []LifecyclePhase{{Name: "End of life", StartDate: "2026-01-01"}},
				PlatformCompatibility: []LifecyclePlatform{{Name: "openshift", Versions: []string{"4.20"}}},
			}}},
		}},
	}
	data := sampleCatalogData()
	data.Catalogs = append([]CatalogResult{custom}, data.Catalogs...)

	got := BuildLifecycle("1.1.0", "5.0.0", "example-operator", sampleCatalogs, data, testNow)
	if got.Status != "Full Support" || got.Compatibility != CompatibilitySupported {
		t.Errorf("got status=%q compatibility=%q, want Full Support/supported from redhat-operators", got.Status, got.Compatibility)
	}
	if len(got.AvailableVersions) != 1 || got.AvailableVersions[0].Catalog != "redhat-operators" {
		t.Errorf("got available_versions %+v, want only redhat-operators", got.AvailableVersions)
	}
}

func TestFilterCatalogs(t *testing.T) {
	a := CatalogResult{Catalog: CatalogSourceInfo{Name: "a", Namespace: "ns"}}
	b := CatalogResult{Catalog: CatalogSourceInfo{Name: "b"}}
	sameNameOtherNS := CatalogResult{Catalog: CatalogSourceInfo{Name: "a", Namespace: "other"}}
	data := CatalogData{Catalogs: []CatalogResult{a, sameNameOtherNS, b}}

	got := filterCatalogs(data, []CatalogSourceInfo{{Name: "b"}, {Name: "a", Namespace: "ns"}, {Name: "missing"}})
	want := CatalogData{Catalogs: []CatalogResult{b, a}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v (requested order, name+namespace match)", got, want)
	}
}
