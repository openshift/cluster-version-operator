package risk_test

import (
	"testing"

	"github.com/openshift/cluster-version-operator/pkg/risk"
)

func TestReasonFromName(t *testing.T) {
	for _, tc := range []struct {
		name     string
		expected string
	}{{
		name:     "AlreadyAcceptable",
		expected: "AlreadyAcceptable",
	}, {
		// the OCPBUGS-147963 case: the upgradeable source always joins its
		// own name to the ClusterOperator name with a hyphen
		name:     "ClusterOperatorUpgradeable-etcd",
		expected: "ClusterOperatorUpgradeableEtcd",
	}, {
		name:     "ClusterOperatorUpgradeable-kube-apiserver",
		expected: "ClusterOperatorUpgradeableKubeApiserver",
	}, {
		name:     "ClusterOperatorUpgradeable-test-operator",
		expected: "ClusterOperatorUpgradeableTestOperator",
	}, {
		// AdminAck risk names embed a gate name, with dots as well as hyphens
		name:     "AdminAck-ack-4.21-kube-1.34-api-removals-in-4.22",
		expected: "AdminAckAck421Kube134ApiRemovalsIn422",
	}, {
		name:     "Underscores_are_legal_in_reasons",
		expected: "Underscores_are_legal_in_reasons",
	}, {
		// underscores are kept, hyphens are camel-cased across
		name:     "Mixed_separators-here",
		expected: "Mixed_separatorsHere",
	}, {
		name:     "Trailing-",
		expected: "Trailing",
	}, {
		name:     "Repeated--separators",
		expected: "RepeatedSeparators",
	}, {
		name:     "A",
		expected: "A",
	}, {
		// nothing usable to build a reason from
		name:     "",
		expected: "",
	}, {
		name:     "-",
		expected: "",
	}, {
		// a reason may not begin with a digit
		name:     "4.21",
		expected: "",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			actual := risk.ReasonFromName(tc.name)
			if actual != tc.expected {
				t.Fatalf("ReasonFromName(%q) = %q, expected %q", tc.name, actual, tc.expected)
			}
			if actual != "" && !risk.ReasonPattern.MatchString(actual) {
				t.Errorf("ReasonFromName(%q) = %q, which does not match %s", tc.name, actual, risk.ReasonPattern)
			}
		})
	}
}

// TestReasonFromNameAcceptsValidNames asserts the invariant the fallback in
// setUpgradeableCondition depends on: every name the risk package considers
// valid converts to a usable reason, so the placeholder reason is unreachable
// for in-tree risk sources.
func TestReasonFromNameAcceptsValidNames(t *testing.T) {
	for _, name := range []string{
		"ClusterVersionUpdating",
		"ClusterVersionOverrides",
		"ResourceDeletionInProgress",
		"AdminAckUnknown",
		"ClusterOperatorUpgradeableUnknown",
		"ClusterOperatorUpgradeable-insights",
		"ClusterOperatorUpgradeable-cluster-autoscaler",
		"ClusterOperatorUpgradeable-x",
		"AdminAck-ack-4.21-kube-1.34-api-removals-in-4.22",
		"Alert.Some.Dotted.Name",
	} {
		t.Run(name, func(t *testing.T) {
			if reason := risk.ReasonFromName(name); reason == "" {
				t.Errorf("valid risk name %q produced no usable reason", name)
			}
		})
	}
}
