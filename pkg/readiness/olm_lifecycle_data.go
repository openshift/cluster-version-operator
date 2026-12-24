package readiness

import (
	"fmt"
	"time"

	semver "github.com/blang/semver/v4"
)

// Values of the lifecycle "compatibility" field.
const (
	CompatibilitySupported   = "supported"
	CompatibilityUnsupported = "unsupported"
	CompatibilityUnknown     = "unknown"
)

const platformOpenShift = "openshift"

var (
	openStart = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	openEnd   = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
)

// majorMinor returns "X.Y" for a tolerant semver string, or false if it does not parse.
func majorMinor(version string) (string, bool) {
	v, err := semver.ParseTolerant(version)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%d.%d", v.Major, v.Minor), true
}

// findLifecycleVersion returns the lifecycle entry whose major.minor matches the bundle version, or nil.
func findLifecycleVersion(lc *LifecyclePackage, version string) *LifecycleVersion {
	if lc == nil {
		return nil
	}
	mm, ok := majorMinor(version)
	if !ok {
		return nil
	}
	for i := range lc.Versions {
		if lvmm, ok := majorMinor(lc.Versions[i].Name); ok && lvmm == mm {
			return &lc.Versions[i]
		}
	}
	return nil
}

// parseDate parses a YYYY-MM-DD date; an empty value yields the given open-ended default.
func parseDate(s string, open time.Time) (time.Time, error) {
	if s == "" {
		return open, nil
	}
	return time.Parse(time.DateOnly, s)
}

// currentPhase returns the name of the phase active on now's date (both dates inclusive).
// On overlap it prefers the phase that starts latest, then the one that ends first.
// Phases with unparsable dates are ignored.
func currentPhase(phases []LifecyclePhase, now time.Time) string {
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var best string
	found := false
	var bestStart, bestEnd time.Time
	for _, p := range phases {
		start, errStart := parseDate(p.StartDate, openStart)
		end, errEnd := parseDate(p.EndDate, openEnd)
		if errStart != nil || errEnd != nil || today.Before(start) || today.After(end) {
			continue
		}
		if !found || start.After(bestStart) || (start.Equal(bestStart) && end.Before(bestEnd)) {
			best, bestStart, bestEnd, found = p.Name, start, end, true
		}
	}
	return best
}

// targetCompatibility reports whether a lifecycle version lists the target OpenShift major.minor.
// It returns unknown when the version, the target, or any valid openshift platform version is missing.
func targetCompatibility(v *LifecycleVersion, target string) string {
	targetMM, ok := majorMinor(target)
	if v == nil || !ok {
		return CompatibilityUnknown
	}
	listed := false
	for _, p := range v.PlatformCompatibility {
		if p.Name != platformOpenShift {
			continue
		}
		for _, ver := range p.Versions {
			mm, ok := majorMinor(ver)
			if !ok {
				continue
			}
			listed = true
			if mm == targetMM {
				return CompatibilitySupported
			}
		}
	}
	if listed {
		return CompatibilityUnsupported
	}
	return CompatibilityUnknown
}

// Lifecycle is the per-operator "lifecycle" block of the olm_operator_lifecycle readiness output.
// Status, Compatibility, OCPVersions and Phases describe the installed version; AvailableVersions lists upgrade candidates.
type Lifecycle struct {
	Status            string             `json:"status"`
	Compatibility     string             `json:"compatibility"`
	OCPVersions       []string           `json:"ocp_versions"`
	Phases            []PhaseInfo        `json:"phases"`
	AvailableVersions []AvailableCatalog `json:"available_versions"`
}

// AvailableCatalog lists a package's upgrade candidates in one catalog. Error reports a catalog or package failure.
type AvailableCatalog struct {
	Catalog          string             `json:"catalog"`
	CatalogNamespace string             `json:"catalog_namespace,omitempty"`
	CatalogPriority  int                `json:"catalog_priority"`
	Error            string             `json:"error,omitempty"`
	Versions         []AvailableVersion `json:"versions,omitempty"`
}

// AvailableVersion is one upgrade candidate: a bundle with its current lifecycle phase (Status) and its
// compatibility with the target OpenShift version (supported or unknown; unsupported bundles are not listed).
type AvailableVersion struct {
	Version       string   `json:"version"`
	Name          string   `json:"name"`
	Channels      []string `json:"channels"`
	Status        string   `json:"status,omitempty"`
	Compatibility string   `json:"compatibility"`
}

// PhaseInfo is a lifecycle phase in readiness output form.
type PhaseInfo struct {
	Name      string `json:"name"`
	StartDate string `json:"start_date,omitempty"`
	EndDate   string `json:"end_date,omitempty"`
}

// toPhaseInfos converts catalog lifecycle phases into readiness output form.
func toPhaseInfos(phases []LifecyclePhase) []PhaseInfo {
	out := make([]PhaseInfo, 0, len(phases))
	for _, p := range phases {
		out = append(out, PhaseInfo(p))
	}
	return out
}

// openShiftVersions returns the OpenShift versions a lifecycle version lists; never nil.
func openShiftVersions(v *LifecycleVersion) []string {
	out := []string{}
	if v == nil {
		return out
	}
	for _, p := range v.PlatformCompatibility {
		if p.Name == platformOpenShift {
			out = append(out, p.Versions...)
		}
	}
	return out
}

// availableVersions lists the package's upgrade candidates per catalog: bundles newer than the installed version that
// are not known to be unsupported on the target. Without a valid installed version (not installed yet, or its CSV is
// missing) nothing counts as newer, so no candidates are listed.
// Catalogs that failed are listed with their error; catalogs without the package are skipped.
func availableVersions(installedVersion, target, pkg string, data CatalogData, now time.Time) []AvailableCatalog {
	installed, installedErr := semver.ParseTolerant(installedVersion)
	out := []AvailableCatalog{}
	for _, c := range data.Catalogs {
		entry := AvailableCatalog{Catalog: c.Catalog.Name, CatalogNamespace: c.Catalog.Namespace, CatalogPriority: c.Catalog.Priority}
		if c.Error != "" {
			entry.Error = c.Error
			out = append(out, entry)
			continue
		}
		pd, ok := c.Packages[pkg]
		if !ok {
			continue
		}
		entry.Error = pd.Error
		for _, b := range pd.Bundles {
			if v, err := semver.ParseTolerant(b.Version); installedErr != nil || err != nil || !v.GT(installed) {
				continue
			}
			lv := findLifecycleVersion(pd.Lifecycle, b.Version)
			compat := targetCompatibility(lv, target)
			if compat == CompatibilityUnsupported {
				continue
			}
			av := AvailableVersion{Version: b.Version, Name: b.Name, Channels: append([]string{}, b.Channels...), Compatibility: compat}
			if lv != nil {
				av.Status = currentPhase(lv.Phases, now)
			}
			entry.Versions = append(entry.Versions, av)
		}
		out = append(out, entry)
	}
	return out
}

// BuildLifecycle builds the lifecycle block for an installed operator from catalog query results.
// catalogs lists the catalogs the operator can come from, in preference order; results from any
// other catalog in data are ignored, so same-named packages elsewhere are never mixed in.
// The installed version's lifecycle comes from the first of those catalogs that has it.
// Missing data never fails: it yields an empty status and unknown compatibility.
func BuildLifecycle(installedVersion, target, pkg string, catalogs []CatalogSourceInfo, data CatalogData, now time.Time) *Lifecycle {
	data = filterCatalogs(data, catalogs)
	lv := installedLifecycleVersion(installedVersion, pkg, data)
	lc := &Lifecycle{
		Compatibility:     targetCompatibility(lv, target),
		OCPVersions:       openShiftVersions(lv),
		Phases:            []PhaseInfo{},
		AvailableVersions: availableVersions(installedVersion, target, pkg, data, now),
	}
	if lv != nil {
		lc.Status = currentPhase(lv.Phases, now)
		lc.Phases = toPhaseInfos(lv.Phases)
	}
	return lc
}

// filterCatalogs keeps only the results for the given catalogs, in the given order.
// Catalogs are matched by name and namespace (empty for ClusterCatalogs).
func filterCatalogs(data CatalogData, catalogs []CatalogSourceInfo) CatalogData {
	out := CatalogData{}
	for _, want := range catalogs {
		for _, c := range data.Catalogs {
			if c.Catalog.Name == want.Name && c.Catalog.Namespace == want.Namespace {
				out.Catalogs = append(out.Catalogs, c)
			}
		}
	}
	return out
}

// installedLifecycleVersion finds the installed version's lifecycle entry in the first catalog that has one.
func installedLifecycleVersion(installedVersion, pkg string, data CatalogData) *LifecycleVersion {
	for _, c := range data.Catalogs {
		if lv := findLifecycleVersion(c.Packages[pkg].Lifecycle, installedVersion); lv != nil {
			return lv
		}
	}
	return nil
}

// LifecycleChecked reports whether at least one of the operator's catalogs answered for the package without a catalog or
// package error, whether or not it had lifecycle data. It is meant for the operators_checked summary counters.
func LifecycleChecked(pkg string, catalogs []CatalogSourceInfo, data CatalogData) bool {
	for _, c := range filterCatalogs(data, catalogs).Catalogs {
		if c.Error == "" && c.Packages[pkg].Error == "" {
			return true
		}
	}
	return false
}

// LifecycleUnavailable reports whether the catalogs had no lifecycle phases for the installed version.
// It is meant for the lifecycle_unavailable summary counters.
func LifecycleUnavailable(lc *Lifecycle) bool {
	return lc == nil || len(lc.Phases) == 0
}
