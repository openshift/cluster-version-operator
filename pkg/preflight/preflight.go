// Package preflight checks the cluster state in advance of an update, and reports any concerns with updating to this release's OpenShift version.
package preflight

import (
	"context"

	configv1 "github.com/openshift/api/config/v1"
)

// Preflight reports concerns with updating to a new release.
type Preflight struct {
	// risks contains the list of risks associated with an update to a new release.
	// The risk names in the list must be unique.
	Risks []configv1.ConditionalUpdateRisk `json:"risks,omitempty"`
}

// Run checks the cluster state in advance of an update, and reports any concerns with updating to this release's OpenShift version.
func Run(ctx context.Context) (*Preflight, error) {
	return &Preflight{
		Risks: []configv1.ConditionalUpdateRisk{
			{
				Name:          "TestRiskB",
				Message:       "Just testing again, so we have two 'preflight' releases we can update between",
				URL:           "https://example.com/test-risk-b",
				MatchingRules: []configv1.ClusterCondition{{Type: "Always"}},
			},
		},
	}, nil
}
