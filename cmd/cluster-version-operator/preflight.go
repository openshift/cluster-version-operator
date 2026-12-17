package main

import (
	"encoding/json"
	"flag"
	"os"

	"github.com/spf13/cobra"

	"github.com/openshift/cluster-version-operator/pkg/preflight"
)

var (
	preflightCmd = &cobra.Command{
		Use:   "preflight",
		Short: "Preflight checks the cluster state in advance of an update, and reports any concerns with updating to this release's OpenShift version.",
		Long: `Preflight checks the cluster state in advance of an update, and reports any concerns with updating to this release's OpenShift version.

Before accepting an update request, the outgoing version's cluster-version operator runs the incoming version's preflight command to check for possible issues that the incoming version wants to surface.`,
		RunE: runPreflightCmd,
	}

	preflightOpts struct {
		outputPath string
	}
)

func init() {
	rootCmd.AddCommand(preflightCmd)
	preflightCmd.PersistentFlags().StringVar(&preflightOpts.outputPath, "output", "", "The output path where the preflight report will be written.  If unset, the report is written to standard output.")
}

func runPreflightCmd(cmd *cobra.Command, args []string) error {
	if err := flag.Set("logtostderr", "true"); err != nil {
		return err
	}

	flag.Parse()

	p, err := preflight.Run(cmd.Context())
	if err != nil {
		return err
	}

	output := os.Stdout
	if preflightOpts.outputPath != "" {
		o, err := os.Create(preflightOpts.outputPath)
		if err != nil {
			return err
		}
		output = o
	}
	defer output.Close()

	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}

	_, err = output.Write(b)
	return err
}
