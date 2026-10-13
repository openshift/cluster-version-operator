package payload

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/blang/semver/v4"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/klog/v2"

	configv1 "github.com/openshift/api/config/v1"
	imagev1 "github.com/openshift/api/image/v1"
	"github.com/openshift/library-go/pkg/manifest"

	"github.com/openshift/cluster-version-operator/lib/capability"
)

var architecture string

func init() {
	klog.InitFlags(flag.CommandLine)
	_ = flag.CommandLine.Lookup("v").Value.Set("2")
	_ = flag.CommandLine.Lookup("alsologtostderr").Value.Set("true")
	architecture = runtime.GOARCH
}

func TestLoadUpdate(t *testing.T) {
	type args struct {
		dir          string
		releaseImage string
	}
	tests := []struct {
		name    string
		args    args
		want    *Update
		wantErr bool
	}{
		{
			name: "ignore files without extensions, load metadata",
			args: args{
				dir:          filepath.Join("..", "cvo", "testdata", "payloadtest"),
				releaseImage: "image:1",
			},
			want: &Update{
				Release: configv1.Release{
					Version:  "1.0.0-abc",
					Image:    "image:1",
					URL:      configv1.URL("https://example.com/v1.0.0-abc"),
					Channels: []string{"channel-a", "channel-b", "channel-c"},
				},
				ImageRef: &imagev1.ImageStream{
					TypeMeta: metav1.TypeMeta{
						Kind:       "ImageStream",
						APIVersion: "image.openshift.io/v1",
					},
					ObjectMeta: metav1.ObjectMeta{
						Name: "1.0.0-abc",
					},
				},
				Architecture: architecture,
				ParsedVersion: semver.Version{
					Major: 1,
					Minor: 0,
					Patch: 0,
					Pre:   []semver.PRVersion{{VersionStr: "abc"}},
				},
				ManifestHash: "DL-FFQ2Uem8=",
				Manifests: []manifest.Manifest{
					{
						OriginalFilename: "0000_10_a_file.json",
						Raw:              mustRead(filepath.Join("..", "cvo", "testdata", "payloadtest", "release-manifests", "0000_10_a_file.json")),
						GVK: schema.GroupVersionKind{
							Kind:    "Test",
							Version: "v1",
						},
						Obj: &unstructured.Unstructured{
							Object: map[string]interface{}{
								"kind":       "Test",
								"apiVersion": "v1",
								"metadata": map[string]interface{}{
									"name":        "file-json",
									"annotations": map[string]interface{}{"include.release.openshift.io/self-managed-high-availability": "true"},
								},
							},
						},
					},
					{
						OriginalFilename: "0000_10_a_file.yaml",
						Raw:              []byte(`{"apiVersion":"v1","kind":"Test","metadata":{"annotations":{"include.release.openshift.io/self-managed-high-availability":"true"},"name":"file-yaml"}}`),
						GVK: schema.GroupVersionKind{
							Kind:    "Test",
							Version: "v1",
						},
						Obj: &unstructured.Unstructured{
							Object: map[string]interface{}{
								"kind":       "Test",
								"apiVersion": "v1",
								"metadata": map[string]interface{}{
									"name":        "file-yaml",
									"annotations": map[string]interface{}{"include.release.openshift.io/self-managed-high-availability": "true"},
								},
							},
						},
					},
					{
						OriginalFilename: "0000_10_a_file.yml",
						Raw:              []byte(`{"apiVersion":"v1","kind":"Test","metadata":{"annotations":{"include.release.openshift.io/self-managed-high-availability":"true"},"name":"file-yml"}}`),
						GVK: schema.GroupVersionKind{
							Kind:    "Test",
							Version: "v1",
						},
						Obj: &unstructured.Unstructured{
							Object: map[string]interface{}{
								"kind":       "Test",
								"apiVersion": "v1",
								"metadata": map[string]interface{}{
									"name":        "file-yml",
									"annotations": map[string]interface{}{"include.release.openshift.io/self-managed-high-availability": "true"},
								},
							},
						},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadUpdate(tt.args.dir, tt.args.releaseImage, "exclude-test", "", DefaultClusterProfile, nil, sets.Set[string]{})
			if (err != nil) != tt.wantErr {
				t.Errorf("loadUpdatePayload() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			// Manifest holds an unexported type of 'resourceID' with a field name of 'id'
			// DeepEqual fails, so here we use cmp.Diff to ignore just that field to avoid false positives
			if diff := cmp.Diff(tt.want, got, cmpopts.IgnoreFields(manifest.Manifest{}, "id")); diff != "" {
				t.Errorf("loadUpdatePayload() = %s", diff)
			}
		})
	}
}

func TestLoadUpdateSkipsUnknownTemplateFields(t *testing.T) {
	update, err := LoadUpdate("testdata/payload-unknown-template", "image:test", "", "", DefaultClusterProfile, nil, sets.Set[string]{})
	if err != nil {
		t.Fatalf("LoadUpdate should not fail when a manifest uses unknown template fields, got: %v", err)
	}

	// The valid manifest (using known .ReleaseImage) should be loaded
	var foundValid bool
	for _, m := range update.Manifests {
		if m.OriginalFilename == "0000_00_valid.yaml" {
			foundValid = true
		}
		// The manifest with unknown .FutureField should be skipped (not loaded)
		if m.OriginalFilename == "0000_50_unknown-field.yaml" {
			t.Error("manifest with unknown template field should have been skipped, but was loaded")
		}
	}
	if !foundValid {
		t.Error("expected valid manifest (0000_00_valid.yaml) to be loaded")
	}
}

func TestLoadUpdateArchitecture(t *testing.T) {
	type args struct {
		dir          string
		releaseImage string
	}
	tests := []struct {
		name    string
		args    args
		want    *Update
		wantErr bool
	}{
		{
			name: "set Multi architecture from payload metadata",
			args: args{
				dir:          filepath.Join("..", "cvo", "testdata", "payloadtestarch"),
				releaseImage: "image:1",
			},
			want: &Update{
				Release: configv1.Release{
					Version:      "1.0.0-abc",
					Image:        "image:1",
					Architecture: configv1.ClusterVersionArchitectureMulti,
					URL:          configv1.URL("https://example.com/v1.0.0-abc"),
					Channels:     []string{"channel-a", "channel-b", "channel-c"},
				},
				ImageRef: &imagev1.ImageStream{
					TypeMeta: metav1.TypeMeta{
						Kind:       "ImageStream",
						APIVersion: "image.openshift.io/v1",
					},
					ObjectMeta: metav1.ObjectMeta{
						Name: "1.0.0-abc",
					},
				},
				Architecture: "Multi",
				ParsedVersion: semver.Version{
					Major: 1,
					Minor: 0,
					Patch: 0,
					Pre:   []semver.PRVersion{{VersionStr: "abc"}},
				},
				ManifestHash: "fvnVhLw92pE=",
				Manifests: []manifest.Manifest{
					{
						OriginalFilename: "0000_10_a_file.json",
						Raw:              mustRead(filepath.Join("..", "cvo", "testdata", "payloadtestarch", "release-manifests", "0000_10_a_file.json")),
						GVK: schema.GroupVersionKind{
							Kind:    "Test",
							Version: "v1",
						},
						Obj: &unstructured.Unstructured{
							Object: map[string]interface{}{
								"kind":       "Test",
								"apiVersion": "v1",
								"metadata": map[string]interface{}{
									"name":        "file",
									"annotations": map[string]interface{}{"include.release.openshift.io/self-managed-high-availability": "true"},
								},
							},
						},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadUpdate(tt.args.dir, tt.args.releaseImage, "exclude-test", "", DefaultClusterProfile, nil, sets.Set[string]{})
			if (err != nil) != tt.wantErr {
				t.Errorf("loadUpdatePayload() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			// Manifest holds an unexported type of 'resourceID' with a field name of 'id'
			// DeepEqual fails, so here we use cmp.Diff to ignore just that field to avoid false positives
			if diff := cmp.Diff(tt.want, got, cmpopts.IgnoreFields(manifest.Manifest{}, "id")); diff != "" {
				t.Errorf("loadUpdatePayload() = %s", diff)
			}
		})
	}
}

func TestGetImplicitlyEnabledCapabilities(t *testing.T) {
	const testsPath = "../cvo/testdata/payloadcapabilitytest/"

	tests := []struct {
		name               string
		pathExt            string
		updateAnnotations  map[string]interface{}
		currentAnnotations map[string]interface{}
		capabilities       capability.ClusterCapabilities
		wantImplicit       sets.Set[configv1.ClusterVersionCapability]
	}{
		{
			name:    "basic",
			pathExt: "test1",
			capabilities: capability.ClusterCapabilities{
				Known:   sets.New[configv1.ClusterVersionCapability]("cap1", "cap2"),
				Enabled: sets.New[configv1.ClusterVersionCapability]("cap1"),
			},
			wantImplicit: sets.New[configv1.ClusterVersionCapability]("cap2"),
		},
		{
			name:    "basic with unknown cap",
			pathExt: "test1",
			capabilities: capability.ClusterCapabilities{
				Known:   sets.New[configv1.ClusterVersionCapability]("cap1"),
				Enabled: sets.New[configv1.ClusterVersionCapability]("cap1"),
			},
			wantImplicit: sets.New[configv1.ClusterVersionCapability]("cap2"),
		},
		{
			name:    "different manifest",
			pathExt: "test2",
		},
		{
			name:    "current manifest not enabled",
			pathExt: "test3",
			capabilities: capability.ClusterCapabilities{
				Known:   sets.New[configv1.ClusterVersionCapability]("cap2"),
				Enabled: sets.New[configv1.ClusterVersionCapability]("cap2"),
			},
		},
		{
			name:    "new cap already enabled",
			pathExt: "test4",
			capabilities: capability.ClusterCapabilities{
				Known:   sets.New[configv1.ClusterVersionCapability]("cap1", "cap2"),
				Enabled: sets.New[configv1.ClusterVersionCapability]("cap1", "cap2"),
			},
		},
		{
			name:    "already implicitly enabled",
			pathExt: "test5",
			capabilities: capability.ClusterCapabilities{
				Known:             sets.New[configv1.ClusterVersionCapability]("cap1", "cap2"),
				Enabled:           sets.New[configv1.ClusterVersionCapability]("cap1"),
				ImplicitlyEnabled: sets.New[configv1.ClusterVersionCapability]("cap2"),
			},
			wantImplicit: sets.New[configv1.ClusterVersionCapability]("cap2"),
		},
		{
			name:    "only add cap once",
			pathExt: "test6",
			capabilities: capability.ClusterCapabilities{
				Known:   sets.New[configv1.ClusterVersionCapability]("cap1", "cap2"),
				Enabled: sets.New[configv1.ClusterVersionCapability]("cap1"),
			},
			wantImplicit: sets.New[configv1.ClusterVersionCapability]("cap2"),
		},
		{
			/*
				Grep manifest file data to understand results:
				$ grep cap ../cvo/testdata/payloadcapabilitytest/test7/current/fil*
				grep cap ../cvo/testdata/payloadcapabilitytest/test7/update/fil*
			*/

			name:    "complex",
			pathExt: "test7",
			capabilities: capability.ClusterCapabilities{
				Known: sets.New[configv1.ClusterVersionCapability](
					"cap1", "cap2", "cap3", "cap4", "cap5", "cap6",
					"cap7", "cap8", "cap9", "cap10", "cap11", "cap12",
					"cap13", "cap14", "cap15", "cap16", "cap17", "cap18",
					"cap19", "cap20", "cap21", "cap22", "cap23", "cap24",
					"cap111", "cap112", "cap113", "cap114", "cap115", "cap116",
					"cap117", "cap118", "cap119", "cap1111", "cap1113", "cap1115",
					"cap1110", "cap1112", "cap1114", "cap1116"),

				Enabled: sets.New[configv1.ClusterVersionCapability](
					"cap1", "cap2", "cap3", "cap4", "cap5", "cap6",
					"cap7", "cap8", "cap9", "cap10", "cap11", "cap12",
					"cap13", "cap14", "cap15", "cap16", "cap17", "cap18",
					"cap19", "cap20", "cap21", "cap22", "cap23", "cap24"),

				ImplicitlyEnabled: sets.New[configv1.ClusterVersionCapability](
					"cap000", "cap111", "cap112", "cap113", "cap114"),
			},
			wantImplicit: sets.New[configv1.ClusterVersionCapability](
				"cap000", "cap111", "cap112", "cap113", "cap114",
				"cap115", "cap116", "cap117", "cap118", "cap119",
				"cap1110", "cap1111", "cap1112", "cap1113", "cap1114",
				"cap1115", "cap1116"),
		},
		{
			name:    "no update manifests",
			pathExt: "test8",
			capabilities: capability.ClusterCapabilities{
				Known:             sets.New[configv1.ClusterVersionCapability]("cap1"),
				Enabled:           sets.New[configv1.ClusterVersionCapability]("cap1"),
				ImplicitlyEnabled: sets.New[configv1.ClusterVersionCapability]("cap1"),
			},
			wantImplicit: sets.New[configv1.ClusterVersionCapability]("cap1"),
		},
		{
			name:    "no current manifests",
			pathExt: "test9",
			capabilities: capability.ClusterCapabilities{
				Known:             sets.New[configv1.ClusterVersionCapability]("cap1"),
				Enabled:           sets.New[configv1.ClusterVersionCapability]("cap1"),
				ImplicitlyEnabled: sets.New[configv1.ClusterVersionCapability]("cap1"),
			},
			wantImplicit: sets.New[configv1.ClusterVersionCapability]("cap1"),
		},
		{
			name:    "duplicate manifests",
			pathExt: "test10",
			capabilities: capability.ClusterCapabilities{
				Known:   sets.New[configv1.ClusterVersionCapability]("cap1", "cap2"),
				Enabled: sets.New[configv1.ClusterVersionCapability]("cap1"),
			},
			wantImplicit: sets.New[configv1.ClusterVersionCapability]("cap2"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := testsPath + tt.pathExt + "/current"
			currentMans, err := readManifestFiles(path)
			if err != nil {
				t.Fatal(err)
			}
			path = testsPath + tt.pathExt + "/update"
			updateMans, err := readManifestFiles(path)
			if err != nil {
				t.Fatal(err)
			}
			// readManifestFiles does not allow dup manifests so hacking in here.
			if tt.pathExt == "test10" {
				updateMans = append(updateMans, updateMans[0])
			}
			caps := GetImplicitlyEnabledCapabilities(updateMans, currentMans, tt.capabilities, sets.Set[string]{}, nil, nil)
			if diff := cmp.Diff(tt.wantImplicit, caps); diff != "" {
				t.Errorf("%s: wantImplicit differs from expected:\n%s", tt.name, diff)
			}
		})
	}
}

func readManifestFiles(path string) ([]manifest.Manifest, error) {
	readFiles, err := os.ReadDir(path)

	// no dir for nil tests
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	files := []string{}
	for _, f := range readFiles {
		if !f.IsDir() {
			files = append(files, path+"/"+f.Name())
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	return manifest.ManifestsFromFiles(files)
}

func mustRead(path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return data
}

// writePayload creates a release payload in a temporary directory. The payload holds
// the metadata of the payloadtest fixture and the given release manifests.
func writePayload(t *testing.T, releaseManifests map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	releaseDir := filepath.Join(dir, "release-manifests")
	for _, d := range []string{filepath.Join(dir, "manifests"), releaseDir} {
		if err := os.Mkdir(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	fixture := filepath.Join("..", "cvo", "testdata", "payloadtest", "release-manifests")
	for _, name := range []string{"release-metadata", "image-references"} {
		if err := os.WriteFile(filepath.Join(releaseDir, name), mustRead(filepath.Join(fixture, name)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range releaseManifests {
		if err := os.WriteFile(filepath.Join(releaseDir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadUpdateRejectsPayloadWithoutIncludedManifests(t *testing.T) {
	// Each manifest carries a different unrecognized feature set, so that
	// each manifest is excluded for a different reason.
	const excludedManifests = 11
	const reportedReasons = 10
	distinctReasons := map[string]string{}
	for i := 0; i < excludedManifests; i++ {
		distinctReasons[fmt.Sprintf("0000_10_test_%02d.yaml", i)] = fmt.Sprintf(`kind: Test
apiVersion: v1
metadata:
  name: test-%02d
  annotations:
    release.openshift.io/feature-set: Unrecognized%02d
`, i, i)
	}

	tests := []struct {
		name         string
		dir          string
		profile      string
		wantMessage  string
		wantContains []string
		wantOmits    []string
	}{
		{
			name:    "cluster profile that no manifest includes",
			dir:     filepath.Join("..", "cvo", "testdata", "payloadtest"),
			profile: "default",
			wantMessage: "The release payload has no manifests after filtering for inclusion. " +
				"4 manifests excluded, including: " +
				"[include.release.openshift.io/default unset, exclude.release.openshift.io/exclude-test=true]",
		},
		{
			name:        "payload without manifests",
			dir:         writePayload(t, nil),
			profile:     DefaultClusterProfile,
			wantMessage: "The release payload has no manifests after filtering for inclusion. 0 manifests excluded.",
		},
		{
			name:    "more excluded manifests than reported reasons",
			dir:     writePayload(t, distinctReasons),
			profile: DefaultClusterProfile,
			wantContains: []string{
				fmt.Sprintf("%d manifests excluded, including: ", excludedManifests),
				`"Unrecognized00"`,
				fmt.Sprintf(`"Unrecognized%02d"`, reportedReasons-1),
			},
			wantOmits: []string{fmt.Sprintf(`"Unrecognized%02d"`, reportedReasons)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadUpdate(tt.dir, "image:1", "exclude-test", "", tt.profile, nil, sets.Set[string]{})

			var updateErr *UpdateError
			if !errors.As(err, &updateErr) {
				t.Fatalf("LoadUpdate() error = %v (%T), want *UpdateError", err, err)
			}
			if updateErr.Reason != "UpdatePayloadIntegrity" {
				t.Errorf("LoadUpdate() reason = %q, want UpdatePayloadIntegrity", updateErr.Reason)
			}
			if tt.wantMessage != "" && updateErr.Message != tt.wantMessage {
				t.Errorf("LoadUpdate() message = %q, want %q", updateErr.Message, tt.wantMessage)
			}
			for _, want := range tt.wantContains {
				if !strings.Contains(updateErr.Message, want) {
					t.Errorf("LoadUpdate() message %q does not contain %q", updateErr.Message, want)
				}
			}
			for _, omit := range tt.wantOmits {
				if strings.Contains(updateErr.Message, omit) {
					t.Errorf("LoadUpdate() message %q contains %q", updateErr.Message, omit)
				}
			}
		})
	}
}
