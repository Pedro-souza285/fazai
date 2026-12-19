package canvas

import "testing"

func TestBaseKey(t *testing.T) {
	tests := []struct {
		name, connector, description, want string
	}{
		{"connector wins", "DP-7", "Dell U3419W", "DP-7"},
		{"description when no connector", "", "Dell U3419W", "Dell U3419W"},
		{"generic when nothing is known", "", "", fallbackKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := baseKey(tt.connector, tt.description); got != tt.want {
				t.Errorf("baseKey(%q, %q) = %q, want %q", tt.connector, tt.description, got, tt.want)
			}
		})
	}
}

func TestUniqueKey(t *testing.T) {
	taken := map[string]bool{}
	has := func(k string) bool { return taken[k] }

	for i, want := range []string{"DP-1", "DP-1#2", "DP-1#3"} {
		got := uniqueKey("DP-1", has)
		if got != want {
			t.Fatalf("claim %d: got %q, want %q", i, got, want)
		}
		taken[got] = true
	}

	// A freed key is reused before a longer one is made up.
	delete(taken, "DP-1#2")
	if got := uniqueKey("DP-1", has); got != "DP-1#2" {
		t.Errorf("after freeing DP-1#2: got %q", got)
	}
	if got := uniqueKey("HDMI-A-1", has); got != "HDMI-A-1" {
		t.Errorf("unrelated base: got %q", got)
	}
}
