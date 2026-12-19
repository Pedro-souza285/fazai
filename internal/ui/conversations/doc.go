// Package conversations is the GTK-free presentation model of the History page: a list of saved
// conversations, the selected one's messages, and a two-step delete.
//
// A Model is confined to the GTK main thread. Blocking reads and writes of the core.Controller run
// on worker goroutines and their results come back through Options.Post, so the UI never waits on
// them. Live streaming text, copy and display formatting belong to the view.
package conversations
