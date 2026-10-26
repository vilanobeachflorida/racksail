package main

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/modules/home"
)

// newUPSEventCommand is what Network UPS Tools' upssched runs for every
// event of a UPS the home module set up, as the NUT user.
func newUPSEventCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "ups-event EVENT",
		Short: "Hand a UPS's event to the panel",
		Long: "Runs as Network UPS Tools' user when upssched reports an event of a UPS the home module set up, such as rack.onbatt. " +
			"It leaves the event in " + home.UPSEventSpool + ", where the panel collects it and raises an alert, and when the UPS has been " +
			"on battery as long as its settings allow, it starts the shutdown at once with upsmon -c fsd.",
		Example: "  racksail ups-event rack.onbatt",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return home.RunUPSEvent(cmd.Context(), args[0], home.UPSEventSpool, &linux.OSRunner{}, time.Now())
		},
	}
}
