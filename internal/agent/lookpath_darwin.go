package agent

// systemBinDirs are the shared install folders missing from the PATH macOS gives an app opened from
// the Finder or at login (/usr/bin:/bin:/usr/sbin:/sbin): Homebrew on Apple silicon, then Homebrew
// on Intel and most installers.
var systemBinDirs = []string{"/opt/homebrew/bin", "/usr/local/bin"}
