package uia

import (
	"errors"
	"slices"
	"testing"
)

// fakeProps answers property reads: missing ids are unsupported, failing ids fail.
type fakeProps struct {
	bools   map[uintptr]bool
	ints    map[uintptr]int32
	failing map[uintptr]bool
}

var errRead = errors.New("read failed")

func (p fakeProps) boolProp(id uintptr) (bool, bool, error) {
	if p.failing[id] {
		return false, false, errRead
	}
	v, ok := p.bools[id]
	return v, ok, nil
}

func (p fakeProps) intProp(id uintptr) (int32, bool, error) {
	if p.failing[id] {
		return 0, false, errRead
	}
	v, ok := p.ints[id]
	return v, ok, nil
}

func TestReadPatterns(t *testing.T) {
	all := fakeProps{
		bools: map[uintptr]bool{propIsInvoke: true, propIsValue: true, propIsToggle: true, propIsSelectionItem: true,
			propIsExpandCollapse: true, propValueIsReadOnly: false, propSelectionItemSelected: true},
		ints: map[uintptr]int32{propToggleState: toggleOn, propExpandCollapseState: expandExpanded},
	}
	var n info
	if err := readPatterns(all, &n); err != nil {
		t.Fatal(err)
	}
	if !n.invoke || !n.valuePattern || !n.toggle || !n.selectItem || !n.expand || n.readOnly || !n.selected ||
		n.toggleState != toggleOn || n.expandState != expandExpanded {
		t.Errorf("all supported: %+v", n)
	}

	// Unsupported properties grant nothing: no pattern, read-only, no state.
	n = info{ctype: ctEdit}
	if err := readPatterns(fakeProps{bools: map[uintptr]bool{propIsValue: true, propIsToggle: true, propIsExpandCollapse: true}}, &n); err != nil {
		t.Fatal(err)
	}
	if !n.readOnly || n.editable() {
		t.Error("an entry whose read-only state is unknown is editable")
	}
	if n.toggleState != noState || n.expandState != noState || n.invoke || n.selectItem {
		t.Errorf("missing states: %+v", n)
	}
	if len(n.actions()) != 1 || n.actions()[0] != "toggle" || slices.Contains(n.states(), "checked") {
		t.Errorf("actions %v states %v", n.actions(), n.states())
	}
	n = info{}
	if err := readPatterns(fakeProps{}, &n); err != nil || n.valuePattern || n.invoke || len(n.actions()) != 0 {
		t.Errorf("nothing supported: %+v %v", n, err)
	}

	// A failed read or release fails the element instead of defaulting.
	for _, id := range []uintptr{propIsInvoke, propIsValue, propIsToggle, propIsSelectionItem, propIsExpandCollapse,
		propValueIsReadOnly, propToggleState, propSelectionItemSelected, propExpandCollapseState} {
		p := fakeProps{bools: all.bools, ints: all.ints, failing: map[uintptr]bool{id: true}}
		n = info{}
		if err := readPatterns(p, &n); !errors.Is(err, errRead) {
			t.Errorf("property %d failing: %v, want the read error", id, err)
		}
	}
}
