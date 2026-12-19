package canvas

import "strconv"

// fallbackKey names a monitor that reports neither a connector nor a description.
const fallbackKey = "monitor"

// baseKey is the preferred key of a monitor: its connector (stable across hotplug and
// restarts), else its description, else a generic name.
func baseKey(connector, description string) string {
	switch {
	case connector != "":
		return connector
	case description != "":
		return description
	}
	return fallbackKey
}

// uniqueKey returns base, or base#2, base#3, … for the first one that is not taken. A key
// is assigned once per monitor object and kept while it lives, so a shifting monitor index
// never renames a surface the renderer already knows.
func uniqueKey(base string, taken func(string) bool) string {
	if !taken(base) {
		return base
	}
	for n := 2; ; n++ {
		k := base + "#" + strconv.Itoa(n)
		if !taken(k) {
			return k
		}
	}
}
