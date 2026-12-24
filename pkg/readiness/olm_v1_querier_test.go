package readiness

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

const myMirrorAllPath = "/catalogs/my-mirror/api/v1/all"

// myMirrorFBC is a second catalog serving a same-named web-terminal package with other bundles and no lifecycle data.
const myMirrorFBC = `{"schema":"olm.package","name":"web-terminal","defaultChannel":"stable"}
{"schema":"olm.channel","name":"stable","package":"web-terminal","entries":[{"name":"web-terminal.v1.11.3"}]}
{"schema":"olm.bundle","name":"web-terminal.v1.11.3","package":"web-terminal","properties":[{"type":"olm.package","value":{"packageName":"web-terminal","version":"1.11.3"}}]}
`

var (
	redhatClusterCatalog = CatalogSourceInfo{Name: "openshift-redhat-operators", Priority: -100}
	myMirrorCatalog      = CatalogSourceInfo{Name: "my-mirror", Priority: 0}
)

// readFixture returns a testdata file's content.
func readFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// myMirrorClusterCatalog returns a Serving ClusterCatalog "my-mirror" with priority 0, served by the same catalogd.
func myMirrorClusterCatalog(t *testing.T) *unstructured.Unstructured {
	cc := loadObject(t, "testdata/redhat-operators-clustercatalog.json")
	cc.SetName("my-mirror")
	cc.SetLabels(map[string]string{catalogNameLabel: "my-mirror"})
	_ = unstructured.SetNestedField(cc.Object, int64(0), "spec", "priority")
	_ = unstructured.SetNestedField(cc.Object, "https://"+catalogdHost+"/catalogs/my-mirror", "status", "urls", "base")
	return cc
}

// replicaSlice returns an EndpointSlice with one ready endpoint for a catalogd replica listening at addr.
func replicaSlice(t *testing.T, name, addr string) *unstructured.Unstructured {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.ParseInt(port, 10, 64)
	ready := true
	return endpointSlice(name, p, endpoint(host, &ready))
}

// catalogdCluster starts a catalogd leader serving content (path -> FBC) and a follower serving nothing, and returns
// the cluster objects that point at them: both ClusterCatalogs, the Service, one EndpointSlice per replica (follower first)
// and the service CA ConfigMap.
func catalogdCluster(t *testing.T, content map[string]string) []runtime.Object {
	cert, caPEM := servingCert(t)
	follower := startCatalogd(t, cert, nil)
	leader := startCatalogd(t, cert, content)
	objs := catalogdObjects(t, caPEM, replicaSlice(t, "catalogd-service-follower", follower), replicaSlice(t, "catalogd-service-leader", leader))
	return append(objs, myMirrorClusterCatalog(t))
}

// listClusterCatalogs returns the ClusterCatalogs among objs.
func listClusterCatalogs(objs []runtime.Object) []unstructured.Unstructured {
	var out []unstructured.Unstructured
	for _, o := range objs {
		if u, ok := o.(*unstructured.Unstructured); ok && u.GetKind() == "ClusterCatalog" {
			out = append(out, *u)
		}
	}
	return out
}

func TestOLMv1QuerierEndToEnd(t *testing.T) {
	objs := catalogdCluster(t, map[string]string{
		redhatAllPath:   readFixture(t, "redhat-operators-fbc.jsonl"),
		myMirrorAllPath: myMirrorFBC,
	})
	q := NewOLMv1Querier(newFakeDynamicClient(objs...))
	data, err := q.Query(context.Background(), []CatalogSourceInfo{redhatClusterCatalog, myMirrorCatalog}, []string{"web-terminal", "cincinnati-operator", "missing"})
	if err != nil {
		t.Fatal(err)
	}

	if len(data.Catalogs) != 2 {
		t.Fatalf("got %d catalog results, want 2", len(data.Catalogs))
	}
	redhat, mirror := data.Catalogs[0], data.Catalogs[1]
	if redhat.Error != "" || mirror.Error != "" {
		t.Fatalf("catalog errors: %q, %q", redhat.Error, mirror.Error)
	}
	if got := len(redhat.Packages["web-terminal"].Bundles); got != 3 || redhat.Packages["web-terminal"].Lifecycle == nil {
		t.Errorf("redhat web-terminal: %d bundles, lifecycle %v; want 3 bundles with lifecycle", got, redhat.Packages["web-terminal"].Lifecycle != nil)
	}
	if _, ok := redhat.Packages["cincinnati-operator"]; !ok {
		t.Error("redhat: cincinnati-operator missing")
	}
	if _, ok := redhat.Packages["missing"]; ok {
		t.Error("redhat: a package that is not in the catalog must be left out")
	}
	if diff := cmp.Diff(map[string]PackageData{"web-terminal": {Bundles: []Bundle{{Name: "web-terminal.v1.11.3", Version: "1.11.3", Channels: []string{"stable"}}}}}, mirror.Packages); diff != "" {
		t.Errorf("my-mirror packages (-want +got):\n%s", diff)
	}

	t.Run("selector picks redhat only: the same-named package in my-mirror is ignored", func(t *testing.T) {
		ce := clusterExtension("web-terminal", map[string]any{"matchLabels": map[string]any{catalogNameLabel: "openshift-redhat-operators"}})
		catalogs, err := ClusterExtensionCatalogs(ce, listClusterCatalogs(objs))
		if err != nil {
			t.Fatal(err)
		}
		lc := BuildLifecycle("1.18.1", "5.0.0", "web-terminal", catalogs, data, testNow)
		if lc.Status != "Full support" || lc.Compatibility != CompatibilitySupported {
			t.Errorf("status %q compatibility %q, want Full support / supported", lc.Status, lc.Compatibility)
		}
		if len(lc.AvailableVersions) != 1 || lc.AvailableVersions[0].Catalog != "openshift-redhat-operators" ||
			lc.AvailableVersions[0].CatalogPriority != -100 || len(lc.AvailableVersions[0].Versions) != 0 {
			// 1.18.1 is the newest bundle, so there is no upgrade candidate.
			t.Errorf("available versions = %+v, want only openshift-redhat-operators (-100), with no candidate newer than 1.18.1", lc.AvailableVersions)
		}
	})

	t.Run("no selector: my-mirror first by priority, lifecycle still found in redhat", func(t *testing.T) {
		catalogs, err := ClusterExtensionCatalogs(clusterExtension("web-terminal", nil), listClusterCatalogs(objs))
		if err != nil {
			t.Fatal(err)
		}
		lc := BuildLifecycle("1.18.1", "5.0.0", "web-terminal", catalogs, data, testNow)
		var got []string
		for _, ac := range lc.AvailableVersions {
			got = append(got, ac.Catalog)
		}
		if diff := cmp.Diff([]string{"my-mirror", "openshift-redhat-operators"}, got); diff != "" {
			t.Errorf("available catalogs (-want +got):\n%s", diff)
		}
		if lc.Status != "Full support" {
			t.Errorf("status %q, want Full support from openshift-redhat-operators", lc.Status)
		}
	})
}

func TestOLMv1QuerierErrors(t *testing.T) {
	tests := []struct {
		name    string
		content map[string]string
		edit    func(objs []runtime.Object)
		wantErr string
	}{{
		name:    "cluster catalog not serving",
		content: map[string]string{redhatAllPath: readFixture(t, "redhat-operators-fbc.jsonl")},
		edit: func(objs []runtime.Object) {
			cc := objs[0].(*unstructured.Unstructured)
			_ = unstructured.SetNestedSlice(cc.Object, []any{map[string]any{"type": "Serving", "status": "False", "reason": "Unavailable"}}, "status", "conditions")
		},
		wantErr: `cluster catalog openshift-redhat-operators is not serving (reason "Unavailable")`,
	}, {
		name:    "no replica serves the catalog",
		content: map[string]string{},
		wantErr: "no catalogd endpoint served /catalogs/openshift-redhat-operators/api/v1/all",
	}, {
		name:    "broken catalog content",
		content: map[string]string{redhatAllPath: `{"schema":"olm.bundle","package":"web-terminal",`},
		wantErr: "read cluster catalog openshift-redhat-operators: decode catalog content",
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := catalogdCluster(t, tt.content)
			if tt.edit != nil {
				tt.edit(objs)
			}
			data, err := NewOLMv1Querier(newFakeDynamicClient(objs...)).Query(context.Background(), []CatalogSourceInfo{redhatClusterCatalog}, []string{"web-terminal"})
			if err != nil {
				t.Fatal(err)
			}
			got := data.Catalogs[0]
			if !strings.Contains(got.Error, tt.wantErr) || got.Packages != nil {
				t.Errorf("result = %+v, want error containing %q and no packages", got, tt.wantErr)
			}
		})
	}
}

func TestOLMv1QuerierFailedCatalogDoesNotStopOthers(t *testing.T) {
	objs := catalogdCluster(t, map[string]string{myMirrorAllPath: myMirrorFBC})
	missing := CatalogSourceInfo{Name: "missing"}
	data, err := NewOLMv1Querier(newFakeDynamicClient(objs...)).Query(context.Background(), []CatalogSourceInfo{missing, myMirrorCatalog}, []string{"web-terminal"})
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Catalogs) != 2 || !strings.Contains(data.Catalogs[0].Error, `"missing" not found`) {
		t.Fatalf("first result = %+v, want a not found error", data.Catalogs)
	}
	if data.Catalogs[1].Error != "" || len(data.Catalogs[1].Packages["web-terminal"].Bundles) != 1 {
		t.Errorf("second result = %+v, want web-terminal from my-mirror", data.Catalogs[1])
	}
}

func TestOLMv1QuerierHonorsDeadline(t *testing.T) {
	cert, caPEM := servingCert(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	dc := newFakeDynamicClient(catalogdObjects(t, caPEM, replicaSlice(t, "catalogd-service-hung", srv.Listener.Addr().String()))...)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	data, err := NewOLMv1Querier(dc).Query(ctx, []CatalogSourceInfo{redhatClusterCatalog}, []string{"web-terminal"})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("query took %s, want it to stop at the caller's deadline", elapsed)
	}
	if !strings.Contains(data.Catalogs[0].Error, "context deadline exceeded") {
		t.Errorf("error = %q, want a deadline error", data.Catalogs[0].Error)
	}
}

func TestOLMv1QuerierQueriesCatalogsInParallel(t *testing.T) {
	cert, caPEM := servingCert(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"schema":"olm.package","name":"web-terminal"}`+"\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done() // catalogd stalls mid-body
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	third := myMirrorClusterCatalog(t)
	third.SetName("third")
	_ = unstructured.SetNestedField(third.Object, "https://"+catalogdHost+"/catalogs/third", "status", "urls", "base")
	objs := append(catalogdObjects(t, caPEM, replicaSlice(t, "catalogd-service-stalled", srv.Listener.Addr().String())), myMirrorClusterCatalog(t), third)

	defer func(d time.Duration) { clusterCatalogQueryTimeout = d }(clusterCatalogQueryTimeout)
	clusterCatalogQueryTimeout = 300 * time.Millisecond
	catalogs := []CatalogSourceInfo{redhatClusterCatalog, myMirrorCatalog, {Name: "third"}}
	start := time.Now()
	data, err := NewOLMv1Querier(newFakeDynamicClient(objs...)).Query(context.Background(), catalogs, []string{"web-terminal"})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*clusterCatalogQueryTimeout {
		t.Errorf("3 stalled catalogs took %s, want about one catalog timeout (%s)", elapsed, clusterCatalogQueryTimeout)
	}
	if len(data.Catalogs) != len(catalogs) {
		t.Fatalf("got %d results, want %d: %+v", len(data.Catalogs), len(catalogs), data.Catalogs)
	}
	for i, c := range data.Catalogs {
		if c.Catalog != catalogs[i] || !strings.Contains(c.Error, "context deadline exceeded") {
			t.Errorf("result %d = %+v, want catalog %v with a deadline error", i, c, catalogs[i])
		}
	}
}
