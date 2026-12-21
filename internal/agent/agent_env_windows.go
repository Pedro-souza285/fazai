package agent

// setProfileDirs points the Windows profile variables at private directories: Windows CLIs
// (and Node/Rust home-dir lookups) read USERPROFILE, APPDATA, LOCALAPPDATA and TEMP/TMP rather
// than HOME and XDG_*, so without these a child would write to the user's real profile.
func (e envSet) setProfileDirs(home, roaming, local, tmp string) {
	e.set("USERPROFILE", home)
	e.set("APPDATA", roaming)
	e.set("LOCALAPPDATA", local)
	e.set("TEMP", tmp)
	e.set("TMP", tmp)
}
