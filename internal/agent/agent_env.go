package agent

import (
	"sort"
	"strings"
)

// envSet is a KEY=VALUE set keyed the way the platform compares names (envFold): on Windows
// "Path" and "PATH" are one entry, so an override can never leave a mixed-case duplicate the
// child might read instead.
type envSet map[string]envEntry

type envEntry struct{ key, value string }

// newEnvSet starts from kv entries, keeping the last value of each name; keep filters names.
func newEnvSet(kvs []string, keep func(key string) bool) envSet {
	e := envSet{}
	for _, kv := range kvs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || (keep != nil && !keep(k)) {
			continue
		}
		e.set(k, v)
	}
	return e
}

// set replaces any entry with the same platform name, keeping key's spelling.
func (e envSet) set(key, value string) { e[envFold(key)] = envEntry{key: key, value: value} }

// list returns KEY=VALUE entries sorted by key, so the result is deterministic.
func (e envSet) list() []string {
	entries := make([]envEntry, 0, len(e))
	for _, en := range e {
		entries = append(entries, en)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
	out := make([]string, 0, len(entries))
	for _, en := range entries {
		out = append(out, en.key+"="+en.value)
	}
	return out
}
