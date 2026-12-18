package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

var (
	Name    = configName
	Version = "not set"
	Commit  = "snapshot"
	Date    = "undefined"
)

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(command.OutOrStdout(), GetVersion(false))
			return err
		},
	}
}

// GetVersion formats the compiled version information.
func GetVersion(doPrint bool) string {
	version := fmt.Sprintf("%s version %s (%s - %s)", Name, Version, Commit, Date)
	if doPrint {
		fmt.Println(version)
	}
	return version
}
