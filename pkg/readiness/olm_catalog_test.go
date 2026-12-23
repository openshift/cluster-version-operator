package readiness

import (
	"encoding/json"
	"reflect"
	"testing"
)

const sampleLifecycleBlob = `{
  "schema": "io.openshift.operators.lifecycles.v1alpha1",
  "package": "example-operator",
  "versions": [{
    "name": "1.1",
    "phases": [
      {"name": "Full Support", "startDate": "2026-11-17", "endDate": "2027-11-17"},
      {"name": "Maintenance Support", "startDate": "2027-11-17"}
    ],
    "platformCompatibility": [{"name": "openshift", "versions": ["5.0", "5.1"]}]
  }]
}`

func TestLifecyclePackageUnmarshal(t *testing.T) {
	var got LifecyclePackage
	if err := json.Unmarshal([]byte(sampleLifecycleBlob), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := LifecyclePackage{
		Schema:  LifecycleSchema,
		Package: "example-operator",
		Versions: []LifecycleVersion{{
			Name: "1.1",
			Phases: []LifecyclePhase{
				{Name: "Full Support", StartDate: "2026-11-17", EndDate: "2027-11-17"},
				{Name: "Maintenance Support", StartDate: "2027-11-17"},
			},
			PlatformCompatibility: []LifecyclePlatform{{Name: "openshift", Versions: []string{"5.0", "5.1"}}},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
