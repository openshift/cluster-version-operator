package readiness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
)

// fbcObject holds the FBC fields the querier needs from olm.bundle (name, properties) and olm.channel (name, entries)
// objects, so each line is decoded once: bundles of old catalogs embed megabytes of manifests.
type fbcObject struct {
	Schema     string `json:"schema"`
	Package    string `json:"package"`
	Name       string `json:"name"`
	Properties []struct {
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	} `json:"properties"`
	Entries []struct {
		Name string `json:"name"`
	} `json:"entries"`
}

// bundleKey identifies a bundle: bundle names are unique only within a package.
type bundleKey struct{ pkg, name string }

// maxFBCLineSize bounds one FBC object in the /all stream. Old catalogs embed bundle manifests: the largest seen is about 4 MB.
const maxFBCLineSize = 64 << 20

// catalogPackages reads an FBC stream in JSON Lines form (a catalog's /api/v1/all) and returns the bundles and lifecycle
// record of each requested package found in it. Only lines that contain a requested package name as a plain quoted
// string, as opm writes it (no escapes), are decoded: old catalogs serve gigabytes, which encoding/json cannot scan
// within the query timeout. Other lines are skipped unchecked.
// A broken stream, a decoded line that is not JSON, or a requested olm.bundle or olm.channel whose fields do not decode
// is an error. Objects of other packages or other schemas are skipped whatever their fields hold: FBC allows custom schemas.
// A lifecycle record that does not decode is reported in PackageData.Error.
func catalogPackages(r io.Reader, packages []string) (map[string]PackageData, error) {
	out := map[string]PackageData{}
	channels := map[bundleKey][]string{}
	needles := make([][]byte, len(packages))
	for i, p := range packages {
		needles[i] = []byte(strconv.Quote(p))
	}
	lr := &lastByteReader{r: r}
	sc := bufio.NewScanner(lr)
	sc.Buffer(make([]byte, 0, 1<<20), maxFBCLineSize)
	for sc.Scan() {
		line := sc.Bytes()
		if !containsAny(line, needles) {
			continue
		}
		// A field of the wrong type does not stop Unmarshal: it fills the other fields, schema and package included,
		// and returns an UnmarshalTypeError, which only matters for the objects whose typed fields are read.
		var obj fbcObject
		err := json.Unmarshal(line, &obj)
		var typeErr *json.UnmarshalTypeError
		if err != nil && !errors.As(err, &typeErr) {
			return nil, fmt.Errorf("decode catalog content: %w", err)
		}
		if !slices.Contains(packages, obj.Package) {
			continue
		}
		if err != nil && (obj.Schema == "olm.bundle" || obj.Schema == "olm.channel") {
			return nil, fmt.Errorf("decode catalog content: %w", err)
		}
		if err := addFBCObject(out, channels, obj, line); err != nil {
			return nil, fmt.Errorf("decode catalog content: %w", err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read catalog content: %w", err)
	}
	if lr.read && lr.last != '\n' {
		return nil, errors.New("read catalog content: stream ends mid-line")
	}
	for pkg, pd := range out {
		for i := range pd.Bundles {
			pd.Bundles[i].Channels = channels[bundleKey{pkg, pd.Bundles[i].Name}]
		}
		out[pkg] = pd
	}
	return out, nil
}

// lastByteReader remembers the last byte read. catalogd ends every object with a newline, so a stream that ends
// otherwise was cut, possibly inside an object of a requested package that the line filter would skip.
type lastByteReader struct {
	r    io.Reader
	last byte
	read bool
}

// Read reads from the underlying reader and records the last byte read.
func (l *lastByteReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if n > 0 {
		l.last, l.read = p[n-1], true
	}
	return n, err
}

// containsAny reports whether line contains any of the needles.
func containsAny(line []byte, needles [][]byte) bool {
	for _, n := range needles {
		if bytes.Contains(line, n) {
			return true
		}
	}
	return false
}

// addFBCObject records one object of a requested package; line is the object's raw JSON, decoded again only for
// (small) lifecycle records. Channels are collected separately because a channel may appear before or after its bundles.
// A bundle whose version does not decode is an error.
func addFBCObject(out map[string]PackageData, channels map[bundleKey][]string, obj fbcObject, line []byte) error {
	pd := out[obj.Package]
	switch obj.Schema {
	case "olm.bundle":
		v, err := obj.version()
		if err != nil {
			return fmt.Errorf("bundle %s: %w", obj.Name, err)
		}
		pd.Bundles = append(pd.Bundles, Bundle{Name: obj.Name, Version: v})
	case "olm.channel":
		for _, e := range obj.Entries {
			k := bundleKey{obj.Package, e.Name}
			channels[k] = append(channels[k], obj.Name)
		}
		return nil
	case LifecycleSchema:
		lc := &LifecyclePackage{}
		if err := json.Unmarshal(line, lc); err != nil {
			pd.Error = fmt.Sprintf("decode lifecycle data: %v", err)
		} else {
			pd.Lifecycle = lc
		}
	default:
		return nil
	}
	out[obj.Package] = pd
	return nil
}

// version returns the bundle version from its olm.package property, or "" if it has none.
func (b fbcObject) version() (string, error) {
	for _, p := range b.Properties {
		if p.Type != "olm.package" {
			continue
		}
		var v struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(p.Value, &v); err != nil {
			return "", fmt.Errorf("decode olm.package property: %w", err)
		}
		return v.Version, nil
	}
	return "", nil
}
