// Package hudmodel reduces core events and HUD interactions into a GTK-free view.
//
// A Model is confined to the GTK main thread. It starts no timers or goroutines:
// the view schedules a timeout for View.NextDeadline and calls Tick, then renders
// the new value returned by View. All user and backend text remains literal text.
package hudmodel
