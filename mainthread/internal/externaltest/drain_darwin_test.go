//go:build darwin

package externaltest

import (
	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/internal/nsapp"
	"github.com/timzifer/appkit/internal/sym"
)

// drainEventsOnly is the event half of Drain, as gomium's
// cAppPumpMacApplicationEvents does it, without running the run loop.
func drainEventsOnly() {
	app := nsapp.Current()
	past := objc.ID(sym.ClsNSDate).Send(sym.SelDistantPast)
	for {
		ev := app.Send(sym.SelNextEventMatchingMaskUntilDateInModeDequeue, ^uint64(0), past, objc.ID(sym.DefaultRunLoopMode), true)
		if ev == 0 {
			return
		}
		app.Send(sym.SelSendEvent, ev)
	}
}
