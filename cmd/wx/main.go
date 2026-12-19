// Command wx is a small CLI for the home weather plugin: read the
// state, fetch it now, and serve the plugin protocol for Conduit.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/jefflaplante/wx"
	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{
		Use:   "wx",
		Short: "The home weather tile: wttr.in conditions and forecast, live ecobee readings, today's tides.",
		Long: "The home weather tile as a Conduit plugin: current conditions and a 3-day\n" +
			"forecast from wttr.in (default Camano+Island), the ecobee's live indoor\n" +
			"readings, and today's tides from the Go tides tool, kept in one state\n" +
			"file that the tile draws from.",
		SilenceUsage: true,
	}
	var dirFlag string
	root.PersistentFlags().StringVar(&dirFlag, "dir", "", "State directory (default ~/.local/share/wx, or $WX_DIR)")

	root.AddCommand(conduitCmd(), versionCmd(), selftestCmd(dirFlag))

	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}

// conduitCmd serves the plugin protocol: `wx conduit
// manifest|call <tool>|view <name>`, request JSON on stdin, one JSON
// document on stdout. This is what the gateway's config entry runs.
func conduitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "conduit",
		Short: "Serve the Conduit plugin protocol (used by the gateway, not by hand).",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// One run is one request, so the signal only matters if the
			// gateway stops us mid-read.
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return wx.RunPlugin(ctx, args, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
}

// selftestCmd runs the whole plugin in process: manifest, every tool
// and every view, asking wttr.in and the tides tool for real. It is how
// an install is tried by hand, with no environment variables or flags.
func selftestCmd(dirFlag string) *cobra.Command {
	return &cobra.Command{
		Use:   "selftest",
		Short: "Exercise the whole plugin once: manifest, every tool, every view, live sources.",
		Long: "Runs everything the manifest declares — the manifest itself, each tool with\n" +
			"the CLI origin (set_place is called with the current place, so it\n" +
			"exercises the write path without moving anything) and the tile drawn in\n" +
			"full. Asks wttr.in and the tides tool for real, so a green run means\n" +
			"this install works. Exit code 0 is every check green.",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			st := wx.NewSelftest(ctx, dirFlag)
			code := st.Report(cmd.OutOrStdout())
			if code != 0 {
				os.Exit(code)
			}
			return nil
		},
	}
}

// versionCmd prints the version; the Makefile bakes a richer one.
func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintf(cmd.OutOrStdout(), "wx %s (commit %s, built %s)\n", wx.Version, wx.Commit, wx.BuildDate)
			return nil
		},
	}
}
