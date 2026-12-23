package readiness

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	catalogdHost      = "catalogd-service.openshift-catalogd.svc"
	catalogdNamespace = "openshift-catalogd"
	redhatAllPath     = "/catalogs/openshift-redhat-operators/api/v1/all"
)

// loadUnstructured reads a cluster object fixture from testdata. Numbers decode as int64, as from the API server.
func loadUnstructured(t *testing.T, name string) *unstructured.Unstructured {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(data); err != nil {
		t.Fatal(err)
	}
	return u
}

// servingCert returns a self-signed certificate for the catalogd Service name and its PEM, standing in for the service CA.
func servingCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		DNSNames:              []string{catalogdHost},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// newCatalogd returns an unstarted catalogd replica: a TLS server presenting cert that serves content by URL path.
// Other paths get 404, as on a replica that has not unpacked the catalog.
func newCatalogd(t *testing.T, cert tls.Certificate, content map[string]string) *httptest.Server {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != catalogdHost || r.Header.Get("Accept-Encoding") != "" {
			http.Error(w, "unexpected host or compression: "+r.Host+" "+r.Header.Get("Accept-Encoding"), http.StatusBadRequest)
			return
		}
		body, ok := content[r.URL.Path]
		if !ok {
			http.Error(w, "404 Not Found", http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	t.Cleanup(srv.Close)
	return srv
}

// startCatalogd starts a catalogd replica (see newCatalogd) and returns its address.
func startCatalogd(t *testing.T, cert tls.Certificate, content map[string]string) string {
	t.Helper()
	srv := newCatalogd(t, cert, content)
	srv.StartTLS()
	return srv.Listener.Addr().String()
}

// startHungEndpoint accepts TCP connections and never answers, like a blackholed endpoint. It returns its address.
func startHungEndpoint(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return l.Addr().String()
}

// endpointSlice returns an EndpointSlice of the catalogd Service with the "https" port and the given endpoints.
func endpointSlice(name string, port int64, endpoints ...map[string]any) *unstructured.Unstructured {
	eps := make([]any, len(endpoints))
	for i, e := range endpoints {
		eps[i] = e
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion":  "discovery.k8s.io/v1",
		"kind":        "EndpointSlice",
		"metadata":    map[string]any{"name": name, "namespace": catalogdNamespace, "labels": map[string]any{"kubernetes.io/service-name": "catalogd-service"}},
		"addressType": "IPv4",
		"ports":       []any{map[string]any{"name": "metrics", "port": int64(7443)}, map[string]any{"name": "https", "port": port}},
		"endpoints":   eps,
	}}
}

// endpoint returns an EndpointSlice endpoint; ready nil leaves the condition unset.
func endpoint(ip string, ready *bool) map[string]any {
	e := map[string]any{"addresses": []any{ip}}
	if ready != nil {
		e["conditions"] = map[string]any{"ready": *ready}
	}
	return e
}

// serviceCAConfigMapObject returns the openshift-service-ca.crt ConfigMap of the catalogd namespace.
func serviceCAConfigMapObject(caPEM string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": serviceCAConfigMap, "namespace": catalogdNamespace},
		"data":       map[string]any{"service-ca.crt": caPEM},
	}}
}

// catalogdObjects returns the real ClusterCatalog and Service fixtures plus the service CA ConfigMap and the given EndpointSlices.
func catalogdObjects(t *testing.T, caPEM string, slices ...*unstructured.Unstructured) []runtime.Object {
	objs := []runtime.Object{
		loadUnstructured(t, "redhat-operators-clustercatalog.json"),
		loadUnstructured(t, "catalogd-service.json"),
		serviceCAConfigMapObject(caPEM),
	}
	for _, s := range slices {
		objs = append(objs, s)
	}
	return objs
}

func TestClusterCatalogTarget(t *testing.T) {
	ready, notReady := true, false
	_, caPEM := servingCert(t)
	dc := newFakeDynamicClient(catalogdObjects(t, caPEM,
		endpointSlice("catalogd-service-a", 8443, endpoint("10.128.0.14", &ready), endpoint("10.129.0.14", &notReady)),
		endpointSlice("catalogd-service-b", 8444, endpoint("10.130.0.14", nil)),
	)...)

	got, err := clusterCatalogTarget(context.Background(), dc, "openshift-redhat-operators")
	if err != nil {
		t.Fatal(err)
	}
	if got.serverName != catalogdHost || got.path != redhatAllPath || got.roots == nil {
		t.Errorf("target = %q %q roots=%v", got.serverName, got.path, got.roots != nil)
	}
	if diff := cmp.Diff([]string{"10.128.0.14:8443", "10.130.0.14:8444"}, got.addrs); diff != "" {
		t.Errorf("addrs (-want +got):\n%s", diff)
	}
}

func TestClusterCatalogTargetErrors(t *testing.T) {
	ready := true
	_, caPEM := servingCert(t)
	slice := endpointSlice("catalogd-service-a", 8443, endpoint("10.128.0.14", &ready))
	tests := []struct {
		name    string
		edit    func(objs []runtime.Object) []runtime.Object
		wantErr string
	}{{
		name:    "cluster catalog missing",
		edit:    func(objs []runtime.Object) []runtime.Object { return objs[1:] },
		wantErr: `"openshift-redhat-operators" not found`,
	}, {
		name: "cluster catalog not serving",
		edit: func(objs []runtime.Object) []runtime.Object {
			cc := objs[0].(*unstructured.Unstructured)
			conds := NestedSlice(cc.Object, "status", "conditions")
			conds[1].(map[string]any)["status"] = "False"
			conds[1].(map[string]any)["reason"] = "Unavailable"
			_ = unstructured.SetNestedSlice(cc.Object, conds, "status", "conditions")
			return objs
		},
		wantErr: `cluster catalog openshift-redhat-operators is not serving (reason "Unavailable")`,
	}, {
		name: "base URL host is not a service name",
		edit: func(objs []runtime.Object) []runtime.Object {
			_ = unstructured.SetNestedField(objs[0].(*unstructured.Unstructured).Object, "https://catalogd.example.com/catalogs/x", "status", "urls", "base")
			return objs
		},
		wantErr: `base URL host "catalogd.example.com" is not a service name`,
	}, {
		name:    "service missing",
		edit:    func(objs []runtime.Object) []runtime.Object { return append(objs[:1:1], objs[2:]...) },
		wantErr: `services "catalogd-service" not found`,
	}, {
		name: "service has no port 443",
		edit: func(objs []runtime.Object) []runtime.Object {
			_ = unstructured.SetNestedField(objs[0].(*unstructured.Unstructured).Object, "https://"+catalogdHost+":8080/catalogs/x", "status", "urls", "base")
			return objs
		},
		wantErr: "service openshift-catalogd/catalogd-service has no port 8080",
	}, {
		name:    "no ready endpoints",
		edit:    func(objs []runtime.Object) []runtime.Object { return objs[:3] },
		wantErr: "service openshift-catalogd/catalogd-service has no ready endpoints",
	}, {
		name:    "service CA missing",
		edit:    func(objs []runtime.Object) []runtime.Object { return append(objs[:2:2], objs[3:]...) },
		wantErr: `configmaps "openshift-service-ca.crt" not found`,
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dc := newFakeDynamicClient(tt.edit(catalogdObjects(t, caPEM, slice))...)
			_, err := clusterCatalogTarget(context.Background(), dc, "openshift-redhat-operators")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestFetchCatalog(t *testing.T) {
	cert, caPEM := servingCert(t)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(caPEM))
	leader := startCatalogd(t, cert, map[string]string{redhatAllPath: "catalog content"})
	follower := startCatalogd(t, cert, nil)
	target := func(addrs ...string) catalogdTarget {
		return catalogdTarget{serverName: catalogdHost, path: redhatAllPath, addrs: addrs, roots: roots}
	}

	for _, order := range [][]string{{leader, follower}, {follower, leader}} {
		body, err := fetchCatalog(context.Background(), target(order...))
		if err != nil {
			t.Fatalf("addrs %v: %v", order, err)
		}
		got, _ := io.ReadAll(body)
		_ = body.Close()
		if string(got) != "catalog content" {
			t.Errorf("addrs %v: body = %q", order, got)
		}
	}

	_, err := fetchCatalog(context.Background(), target(follower, follower))
	if err == nil || !strings.Contains(err.Error(), follower+": HTTP 404 Not Found; "+follower+": HTTP 404 Not Found") {
		t.Errorf("every endpoint 404: error = %v", err)
	}
}

func TestFetchCatalogVerifiesTLS(t *testing.T) {
	cert, _ := servingCert(t)
	_, otherCA := servingCert(t)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(otherCA))
	leader := startCatalogd(t, cert, map[string]string{redhatAllPath: "catalog content"})

	_, err := fetchCatalog(context.Background(), catalogdTarget{serverName: catalogdHost, path: redhatAllPath, addrs: []string{leader}, roots: roots})
	if err == nil || !strings.Contains(err.Error(), "certificate signed by unknown authority") {
		t.Errorf("error = %v, want an unknown authority error", err)
	}
}

func TestFetchCatalogUnreachable(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	cert, caPEM := servingCert(t)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(caPEM))
	leader := startCatalogd(t, cert, map[string]string{redhatAllPath: "catalog content"})

	body, err := fetchCatalog(context.Background(), catalogdTarget{serverName: catalogdHost, path: redhatAllPath, addrs: []string{addr, leader}, roots: roots})
	if err != nil {
		t.Fatalf("an unreachable endpoint must not stop the next one: %v", err)
	}
	_ = body.Close()
}

func TestFetchCatalogClosesConnection(t *testing.T) {
	cert, caPEM := servingCert(t)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(caPEM))
	srv := newCatalogd(t, cert, map[string]string{redhatAllPath: "catalog content"})
	closed := make(chan struct{}, 1)
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed {
			closed <- struct{}{}
		}
	}
	srv.StartTLS()

	body, err := fetchCatalog(context.Background(), catalogdTarget{serverName: catalogdHost, path: redhatAllPath, addrs: []string{srv.Listener.Addr().String()}, roots: roots})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(body)
	_ = body.Close()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Error("the connection stayed open after the body was read and closed")
	}
}

func TestFetchCatalogSkipsHungEndpoint(t *testing.T) {
	cert, caPEM := servingCert(t)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(caPEM))
	hung := startHungEndpoint(t)
	leader := startCatalogd(t, cert, map[string]string{redhatAllPath: "catalog content"})
	defer func(d time.Duration) { endpointAttemptTimeout = d }(endpointAttemptTimeout)
	endpointAttemptTimeout = 200 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	body, err := fetchCatalog(ctx, catalogdTarget{serverName: catalogdHost, path: redhatAllPath, addrs: []string{hung, leader}, roots: roots})
	if err != nil {
		t.Fatalf("a hung endpoint must not use up the budget before the leader is tried: %v", err)
	}
	_ = body.Close()
}

// slowCatalogd starts a catalogd replica that delays both its TLS handshake and its response headers by delay.
func slowCatalogd(t *testing.T, cert tls.Certificate, content map[string]string, delay time.Duration) string {
	t.Helper()
	srv := newCatalogd(t, cert, content)
	serve := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		serve.ServeHTTP(w, r)
	})
	srv.TLS.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		time.Sleep(delay)
		return nil, nil
	}
	srv.StartTLS()
	return srv.Listener.Addr().String()
}

func TestFetchCatalogBoundsWholeAttempt(t *testing.T) {
	cert, caPEM := servingCert(t)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(caPEM))
	defer func(d time.Duration) { endpointAttemptTimeout = d }(endpointAttemptTimeout)
	endpointAttemptTimeout = 200 * time.Millisecond
	slow := slowCatalogd(t, cert, map[string]string{redhatAllPath: "catalog content"}, 150*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	body, err := fetchCatalog(ctx, catalogdTarget{serverName: catalogdHost, path: redhatAllPath, addrs: []string{slow}, roots: roots})
	if err == nil {
		_ = body.Close()
		t.Fatal("an endpoint slow in every phase must be abandoned once the whole attempt exceeds endpointAttemptTimeout")
	}
}

func TestFetchCatalogBodyNotBoundByAttemptTimeout(t *testing.T) {
	cert, caPEM := servingCert(t)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(caPEM))
	defer func(d time.Duration) { endpointAttemptTimeout = d }(endpointAttemptTimeout)
	endpointAttemptTimeout = 200 * time.Millisecond
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "first half, ")
		w.(http.Flusher).Flush()
		time.Sleep(400 * time.Millisecond)
		_, _ = io.WriteString(w, "second half")
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	body, err := fetchCatalog(context.Background(), catalogdTarget{serverName: catalogdHost, path: redhatAllPath, addrs: []string{srv.Listener.Addr().String()}, roots: roots})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = body.Close() }()
	got, err := io.ReadAll(body)
	if err != nil || string(got) != "first half, second half" {
		t.Errorf("body = %q, err = %v; a body slower than endpointAttemptTimeout must still be read in full", got, err)
	}
}
