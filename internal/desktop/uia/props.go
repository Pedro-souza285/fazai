package uia

import "fmt"

// Pattern properties read from the cache (UIA_*PropertyId, UIAutomationClient.h).
const (
	propIsExpandCollapse      = 30028
	propIsInvoke              = 30031
	propIsSelectionItem       = 30036
	propIsToggle              = 30041
	propIsValue               = 30043
	propValueIsReadOnly       = 30046
	propExpandCollapseState   = 30070
	propSelectionItemSelected = 30079
	propToggleState           = 30086
)

// propReader reads one cached property of an element. present is false when the element does not
// support the property (UI Automation answers with another type or its "not supported" value);
// err is a failed read or a failed release of what was read.
type propReader interface {
	boolProp(id uintptr) (val, present bool, err error)
	intProp(id uintptr) (val int32, present bool, err error)
}

// readPatterns fills n's pattern flags and states. An unsupported property never grants anything:
// no pattern, no action, read-only for a Value pattern, no toggle or expand state. A failed read
// fails the element, so nothing is decided on a guess.
func readPatterns(r propReader, n *info) error {
	flag := func(id uintptr, dst *bool, missing bool) error {
		v, ok, err := r.boolProp(id)
		if err != nil {
			return fmt.Errorf("uia: property %d: %w", id, err)
		}
		if !ok {
			v = missing
		}
		*dst = v
		return nil
	}
	state := func(id uintptr, dst *int32) error {
		v, ok, err := r.intProp(id)
		if err != nil {
			return fmt.Errorf("uia: property %d: %w", id, err)
		}
		if !ok {
			v = noState
		}
		*dst = v
		return nil
	}
	n.toggleState, n.expandState = noState, noState
	for _, p := range []struct {
		id  uintptr
		dst *bool
	}{
		{propIsInvoke, &n.invoke}, {propIsValue, &n.valuePattern}, {propIsToggle, &n.toggle},
		{propIsSelectionItem, &n.selectItem}, {propIsExpandCollapse, &n.expand},
	} {
		if err := flag(p.id, p.dst, false); err != nil {
			return err
		}
	}
	if n.valuePattern {
		if err := flag(propValueIsReadOnly, &n.readOnly, true); err != nil {
			return err
		}
	}
	if n.toggle {
		if err := state(propToggleState, &n.toggleState); err != nil {
			return err
		}
	}
	if n.selectItem {
		if err := flag(propSelectionItemSelected, &n.selected, false); err != nil {
			return err
		}
	}
	if n.expand {
		if err := state(propExpandCollapseState, &n.expandState); err != nil {
			return err
		}
	}
	return nil
}
