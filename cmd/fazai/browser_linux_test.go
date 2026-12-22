package main

// The browsers' folders below ~/.config, and where "all" writes a manifest, in order.
const (
	chromeDir   = "google-chrome"
	chromiumDir = "chromium"
	braveDir    = "BraveSoftware/Brave-Browser"
)

var allBrowserDirs = []string{chromeDir, chromiumDir, "net.imput.helium", braveDir}
