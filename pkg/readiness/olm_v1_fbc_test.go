package readiness

import (
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/google/go-cmp/cmp"
)

// openFBC opens an FBC stream fixture from testdata.
func openFBC(t *testing.T, name string) *os.File {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestCatalogPackagesFixture(t *testing.T) {
	got, err := catalogPackages(openFBC(t, "redhat-operators-fbc.jsonl"), []string{"web-terminal", "cincinnati-operator", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["missing"]; ok {
		t.Error("a package that is not in the catalog must be left out")
	}

	wt := got["web-terminal"]
	wantBundles := []Bundle{
		{Name: "web-terminal.v1.10.0-0.1720402943.p", Version: "1.10.0+0.1720402943.p", Channels: []string{"fast"}},
		{Name: "web-terminal.v1.17.3", Version: "1.17.3", Channels: []string{"fast"}},
		{Name: "web-terminal.v1.18.1", Version: "1.18.1", Channels: []string{"fast"}},
	}
	if diff := cmp.Diff(wantBundles, wt.Bundles); diff != "" {
		t.Errorf("web-terminal bundles (-want +got):\n%s", diff)
	}
	if wt.Lifecycle == nil || wt.Lifecycle.Package != "web-terminal" || len(wt.Lifecycle.Versions) != 16 {
		t.Errorf("web-terminal lifecycle = %+v, want 16 versions", wt.Lifecycle)
	}
	if wt.Error != "" {
		t.Errorf("web-terminal error = %q", wt.Error)
	}

	co := got["cincinnati-operator"]
	wantCO := PackageData{Bundles: []Bundle{{Name: "update-service-operator.v5.0.3", Version: "5.0.3", Channels: []string{"v1"}}}}
	if diff := cmp.Diff(wantCO, co); diff != "" {
		t.Errorf("cincinnati-operator (-want +got):\n%s", diff)
	}
}

func TestCatalogPackages(t *testing.T) {
	tests := []struct {
		name string
		fbc  string
		want map[string]PackageData
	}{{
		name: "channels before and after bundles; a bundle in two channels; a bundle in none",
		fbc: `{"schema":"olm.channel","name":"stable","package":"p","entries":[{"name":"p.v1"},{"name":"p.v2"}]}
{"schema":"olm.bundle","name":"p.v1","package":"p","properties":[{"type":"olm.package","value":{"packageName":"p","version":"1.0.0"}}]}
{"schema":"olm.bundle","name":"p.v2","package":"p","properties":[{"type":"olm.gvk","value":{}},{"type":"olm.package","value":{"packageName":"p","version":"2.0.0"}}]}
{"schema":"olm.bundle","name":"p.v3","package":"p","properties":[{"type":"olm.package","value":{"packageName":"p","version":"3.0.0"}}]}
{"schema":"olm.channel","name":"fast","package":"p","entries":[{"name":"p.v2"}]}`,
		want: map[string]PackageData{"p": {Bundles: []Bundle{
			{Name: "p.v1", Version: "1.0.0", Channels: []string{"stable"}},
			{Name: "p.v2", Version: "2.0.0", Channels: []string{"stable", "fast"}},
			{Name: "p.v3", Version: "3.0.0"},
		}}},
	}, {
		name: "objects of other packages are skipped, including ones that mention the package",
		fbc: `{"schema":"olm.bundle","name":"o.v1","package":"other","properties":"not a list"}
{"schema":"io.openshift.operators.lifecycles.v1alpha1","package":"other","versions":"not a list"}
{"schema":"olm.bundle","name":"o.v2","package":"other","properties":[{"type":"olm.package.required","value":{"packageName":"p"}}]}
{"schema":"olm.bundle","name":"p2.v1","package":"p2","properties":[{"type":"olm.package","value":{"packageName":"p2","version":"1.0.0"}}]}
{"schema":"olm.bundle","package":"other","properties":"not a list","note":"p"}
{"schema":"my.custom.schema","package":"other","entries":{"ref":"p"}}
{"schema":"olm.bundle","name":"p.v1","package":"p","properties":[{"type":"olm.package","value":{"packageName":"p","version":"1.0.0"}}]}`,
		want: map[string]PackageData{"p": {Bundles: []Bundle{{Name: "p.v1", Version: "1.0.0"}}}},
	}, {
		name: "objects of the package in schemas the querier does not read are skipped, whatever their fields",
		fbc: `{"schema":"my.custom.schema","package":"p","name":{"not":"a string"},"properties":{"a":1},"entries":"x"}
{"schema":"olm.bundle","name":"p.v1","package":"p","properties":[{"type":"olm.package","value":{"packageName":"p","version":"1.0.0"}}]}`,
		want: map[string]PackageData{"p": {Bundles: []Bundle{{Name: "p.v1", Version: "1.0.0"}}}},
	}, {
		name: "a lifecycle record that does not decode is a package error; bundles are kept",
		fbc: `{"schema":"olm.bundle","name":"p.v1","package":"p","properties":[{"type":"olm.package","value":{"packageName":"p","version":"1.0.0"}}]}
{"schema":"io.openshift.operators.lifecycles.v1alpha1","package":"p","versions":"not a list"}`,
		want: map[string]PackageData{"p": {
			Bundles: []Bundle{{Name: "p.v1", Version: "1.0.0"}},
			Error:   "decode lifecycle data: json: cannot unmarshal string into Go struct field LifecyclePackage.versions of type []readiness.LifecycleVersion",
		}},
	}, {
		name: "a bundle without an olm.package property has no version",
		fbc:  `{"schema":"olm.bundle","name":"p.v1","package":"p","properties":[{"type":"olm.gvk","value":{}}]}`,
		want: map[string]PackageData{"p": {Bundles: []Bundle{{Name: "p.v1"}}}},
	}, {
		name: "empty catalog",
		want: map[string]PackageData{},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fbc := tt.fbc
			if fbc != "" {
				fbc += "\n" // catalogd ends every object with a newline
			}
			got, err := catalogPackages(strings.NewReader(fbc), []string{"p"})
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("packages (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCatalogPackagesSameBundleNameInTwoPackages(t *testing.T) {
	fbc := `{"schema":"olm.channel","name":"p-stable","package":"p","entries":[{"name":"shared.v1"}]}
{"schema":"olm.bundle","name":"shared.v1","package":"p","properties":[{"type":"olm.package","value":{"packageName":"p","version":"1.0.0"}}]}
{"schema":"olm.bundle","name":"shared.v1","package":"q","properties":[{"type":"olm.package","value":{"packageName":"q","version":"1.0.0"}}]}
{"schema":"olm.channel","name":"q-fast","package":"q","entries":[{"name":"shared.v1"}]}
`
	got, err := catalogPackages(strings.NewReader(fbc), []string{"p", "q"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]PackageData{
		"p": {Bundles: []Bundle{{Name: "shared.v1", Version: "1.0.0", Channels: []string{"p-stable"}}}},
		"q": {Bundles: []Bundle{{Name: "shared.v1", Version: "1.0.0", Channels: []string{"q-fast"}}}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("packages (-want +got):\n%s", diff)
	}
}

func TestCatalogPackagesBrokenStream(t *testing.T) {
	tests := []struct {
		name    string
		r       io.Reader
		wantErr string
	}{{
		name: "truncated object of a requested package",
		r: strings.NewReader(`{"schema":"olm.bundle","name":"p.v1","package":"p"}
{"schema":"olm.bundle","package":"p","name":`),
		wantErr: "decode catalog content: unexpected end of JSON input",
	}, {
		name: "stream cut before the package name closes",
		r: strings.NewReader(`{"schema":"olm.bundle","name":"p.v1","package":"p"}
{"schema":"olm.bundle","package":"p`),
		wantErr: "read catalog content: stream ends mid-line",
	}, {
		name:    "malformed bundle of a requested package",
		r:       strings.NewReader(`{"schema":"olm.bundle","name":"p.v1","package":"p","properties":"not a list"}`),
		wantErr: "decode catalog content: json: cannot unmarshal string into Go struct field fbcObject.properties",
	}, {
		name:    "malformed channel of a requested package",
		r:       strings.NewReader(`{"schema":"olm.channel","name":"stable","package":"p","entries":{"name":"p.v1"}}`),
		wantErr: "decode catalog content: json: cannot unmarshal object into Go struct field fbcObject.entries",
	}, {
		name:    "olm.package property of a requested bundle that does not decode",
		r:       strings.NewReader(`{"schema":"olm.bundle","name":"p.v1","package":"p","properties":[{"type":"olm.package","value":"not an object"}]}` + "\n"),
		wantErr: "decode catalog content: bundle p.v1: decode olm.package property: json: cannot unmarshal string",
	}, {
		name:    "stream fails while reading",
		r:       io.MultiReader(strings.NewReader(`{"schema":"olm.bundle","name":"p.v1","package":"p"}`+"\n"), iotest.ErrReader(io.ErrUnexpectedEOF)),
		wantErr: "read catalog content: unexpected EOF",
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := catalogPackages(tt.r, []string{"p"})
			if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to start with %q", err, tt.wantErr)
			}
		})
	}
}
