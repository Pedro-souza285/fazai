package wayland

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// XKB keymaps for the Linux Wayland virtual keyboard (zwp_virtual_keyboard_v1).
//
// A virtual keyboard sends evdev keycodes interpreted through a keymap the client uploads. fazai
// uploads its own, so typing never depends on the user's layout. Its base layout is a US keyboard
// on the real evdev keycodes: apps that look at the physical key rather than the keysym (Chromium
// derives KeyboardEvent.code, and keyCode for anything that is not a letter or digit, from it) see
// the key a person would have pressed. A key on the wrong code is not cosmetic: a space on evdev 14
// reaches web pages as code=Backspace keyCode=8 and deletes the previous character.
//
// Characters a US keyboard lacks go on extra keycodes (xkbTextKeycodes), one per character on
// level 1, in keymaps built for the text at hand. Characters outside the BMP still cannot reach
// Chromium as keys; Type sends text through the input method where it can (input_im.go).

const (
	evdevOffset = 8
	// xkbFirstKeycode is the lowest keycode a keymap declares; xkb keycode 8 (evdev 0,
	// KEY_RESERVED) is never sent.
	xkbFirstKeycode = 9
	xkbLastKeycode  = 255
)

// Real modifier masks as the virtual keyboard's modifiers request expects them.
const (
	modShift   uint32 = 1 << 0
	modControl uint32 = 1 << 2
	modMod1    uint32 = 1 << 3 // Alt
	modMod4    uint32 = 1 << 6 // Super
)

type xkbBaseKey struct {
	evdev  uint32
	syms   []string // level 1, then level 2 (Shift) if the key has one
	mod    uint32   // modifier mask the key sets while held, 0 for ordinary keys
	modMap string   // xkb modifier_map name
}

func (k xkbBaseKey) keycode() uint32 { return k.evdev + evdevOffset }

// xkbBaseKeys is the base layout: a US keyboard on Linux evdev codes (linux/input-event-codes.h).
var xkbBaseKeys = func() []xkbBaseKey {
	keys := []xkbBaseKey{
		{evdev: 42, syms: []string{"Shift_L"}, mod: modShift, modMap: "Shift"},
		{evdev: 54, syms: []string{"Shift_R"}, mod: modShift, modMap: "Shift"},
		{evdev: 29, syms: []string{"Control_L"}, mod: modControl, modMap: "Control"},
		{evdev: 97, syms: []string{"Control_R"}, mod: modControl, modMap: "Control"},
		{evdev: 56, syms: []string{"Alt_L"}, mod: modMod1, modMap: "Mod1"},
		{evdev: 100, syms: []string{"Alt_R"}, mod: modMod1, modMap: "Mod1"},
		{evdev: 125, syms: []string{"Super_L"}, mod: modMod4, modMap: "Mod4"},
		{evdev: 126, syms: []string{"Super_R"}, mod: modMod4, modMap: "Mod4"},
		{evdev: 28, syms: []string{"Return"}},
		// Shift+Tab is ISO_Left_Tab, GTK's backward focus move.
		{evdev: 15, syms: []string{"Tab", "ISO_Left_Tab"}},
		{evdev: 1, syms: []string{"Escape"}},
		{evdev: 14, syms: []string{"BackSpace"}},
		{evdev: 111, syms: []string{"Delete"}},
		{evdev: 57, syms: []string{"space"}},
		{evdev: 58, syms: []string{"Caps_Lock"}},
		{evdev: 110, syms: []string{"Insert"}},
		{evdev: 105, syms: []string{"Left"}},
		{evdev: 103, syms: []string{"Up"}},
		{evdev: 106, syms: []string{"Right"}},
		{evdev: 108, syms: []string{"Down"}},
		{evdev: 102, syms: []string{"Home"}},
		{evdev: 107, syms: []string{"End"}},
		{evdev: 104, syms: []string{"Prior"}},
		{evdev: 109, syms: []string{"Next"}},
	}
	for i := 1; i <= 12; i++ {
		ev := uint32(58 + i) // F1..F10 are 59..68
		if i > 10 {
			ev = uint32(87 + i - 11) // F11 87, F12 88
		}
		keys = append(keys, xkbBaseKey{evdev: ev, syms: []string{fmt.Sprintf("F%d", i)}})
	}
	// Letters, with the capital on level 2 so Shift+letter matches shortcuts like Ctrl+Shift+U.
	for i, row := range []string{"qwertyuiop", "asdfghjkl", "zxcvbnm"} {
		first := []uint32{16, 30, 44}[i]
		for j, c := range row {
			keys = append(keys, xkbBaseKey{evdev: first + uint32(j), syms: []string{string(c), strings.ToUpper(string(c))}})
		}
	}
	for i, pair := range [][2]string{
		{"1", "exclam"}, {"2", "at"}, {"3", "numbersign"}, {"4", "dollar"}, {"5", "percent"},
		{"6", "asciicircum"}, {"7", "ampersand"}, {"8", "asterisk"}, {"9", "parenleft"}, {"0", "parenright"},
	} {
		keys = append(keys, xkbBaseKey{evdev: uint32(2 + i), syms: pair[:]})
	}
	for _, k := range []struct {
		evdev      uint32
		low, upper string
	}{
		{41, "grave", "asciitilde"}, {12, "minus", "underscore"}, {13, "equal", "plus"},
		{26, "bracketleft", "braceleft"}, {27, "bracketright", "braceright"}, {43, "backslash", "bar"},
		{39, "semicolon", "colon"}, {40, "apostrophe", "quotedbl"},
		{51, "comma", "less"}, {52, "period", "greater"}, {53, "slash", "question"},
	} {
		keys = append(keys, xkbBaseKey{evdev: k.evdev, syms: []string{k.low, k.upper}})
	}
	return keys
}()

// usRunes maps each character the base layout types to its key and whether Shift is needed.
var usRunes = func() map[rune]runeKey {
	named := map[string]rune{
		"exclam": '!', "at": '@', "numbersign": '#', "dollar": '$', "percent": '%', "asciicircum": '^',
		"ampersand": '&', "asterisk": '*', "parenleft": '(', "parenright": ')',
		"grave": '`', "asciitilde": '~', "minus": '-', "underscore": '_', "equal": '=', "plus": '+',
		"bracketleft": '[', "braceleft": '{', "bracketright": ']', "braceright": '}', "backslash": '\\',
		"bar": '|', "semicolon": ';', "colon": ':', "apostrophe": '\'', "quotedbl": '"', "comma": ',',
		"less": '<', "period": '.', "greater": '>', "slash": '/', "question": '?',
		"space": ' ', "Return": '\n', "Tab": '\t',
	}
	out := map[rune]runeKey{}
	for _, k := range xkbBaseKeys {
		for level, sym := range k.syms {
			r, ok := named[sym]
			if !ok && len(sym) == 1 {
				r, ok = rune(sym[0]), true
			}
			if ok && k.mod == 0 {
				out[r] = runeKey{kc: k.keycode(), shift: level == 1}
			}
		}
	}
	return out
}()

type runeKey struct {
	kc    uint32
	shift bool
}

// xkbTextKeycodes are the keycodes for characters outside the base layout. Chromium drops key
// events whose evdev code it has no DomCode for, and derives keyCode from the DomCode when the
// character is not a letter or digit, so these are real keys whose keyCode nothing acts on: F13-F24,
// the keypad without Enter (keyCode 13 would submit forms), and the ISO and JIS extra keys.
var xkbTextKeycodes = func() []uint32 {
	evdev := []uint32{
		183, 184, 185, 186, 187, 188, 189, 190, 191, 192, 193, 194, // F13-F24
		55, 71, 72, 73, 74, 75, 76, 77, 78, 79, 80, 81, 82, 83, 98, 117, 121, 179, 180, // keypad
		86, 89, 124, // 102nd (ISO <>), RO, YEN
	}
	out := make([]uint32, len(evdev))
	for i, c := range evdev {
		out[i] = c + evdevOffset
	}
	return out
}()

// xkbTokenKeysym maps key tokens to base-layout keysyms.
var xkbTokenKeysym = map[string]string{
	"backspace": "BackSpace", "tab": "Tab", "enter": "Return", "return": "Return",
	"shift": "Shift_L", "lshift": "Shift_L", "shiftleft": "Shift_L", "rshift": "Shift_R", "shiftright": "Shift_R",
	"ctrl": "Control_L", "control": "Control_L", "lctrl": "Control_L", "controlleft": "Control_L",
	"rctrl": "Control_R", "controlright": "Control_R",
	"alt": "Alt_L", "option": "Alt_L", "lalt": "Alt_L", "altleft": "Alt_L", "ralt": "Alt_R", "altright": "Alt_R",
	"capslock": "Caps_Lock", "escape": "Escape", "esc": "Escape", "space": "space", "insert": "Insert",
	"pageup": "Prior", "pagedown": "Next", "end": "End", "home": "Home",
	"left": "Left", "up": "Up", "right": "Right", "down": "Down",
	"delete": "Delete", "del": "Delete",
	"cmd": "Super_L", "command": "Super_L", "meta": "Super_L", "super": "Super_L", "win": "Super_L",
	"lcmd": "Super_L", "metaleft": "Super_L", "rcmd": "Super_R", "metaright": "Super_R",
}

func init() {
	for i := 1; i <= 12; i++ {
		xkbTokenKeysym[fmt.Sprintf("f%d", i)] = fmt.Sprintf("F%d", i)
	}
}

// baseKeycode returns the xkb keycode and modifier mask for a key token: a name from
// xkbTokenKeysym or a single character a US keyboard types without Shift ("a", "1", "/").
func baseKeycode(token string) (keycode uint32, mod uint32, ok bool) {
	t := strings.ToLower(strings.TrimSpace(token))
	if sym, found := xkbTokenKeysym[t]; found {
		for _, k := range xkbBaseKeys {
			if k.syms[0] == sym {
				return k.keycode(), k.mod, true
			}
		}
		return 0, 0, false
	}
	if rs := []rune(t); len(rs) == 1 {
		if k, found := usRunes[rs[0]]; found && !k.shift {
			return k.kc, 0, true
		}
	}
	return 0, 0, false
}

// textKeysymName names the keysym for one typed character, or "" if it cannot be typed.
func textKeysymName(r rune) string {
	switch r {
	case '\n', '\r':
		return "Return"
	case '\t':
		return "Tab"
	}
	// IsPrint takes no space but U+0020; the others (no-break, thin, ideographic) have keysyms too.
	if !unicode.IsPrint(r) && !unicode.Is(unicode.Zs, r) {
		return ""
	}
	// xkbcommon resolves Uxxxx names to the Latin-1 keysym below 0x100 and to 0x1000000+cp above.
	return fmt.Sprintf("U%04X", r)
}

// baseRuneKeycode returns the base-layout key that types r and whether it needs Shift.
func baseRuneKeycode(r rune) (runeKey, bool) {
	if r == '\r' {
		r = '\n'
	}
	k, ok := usRunes[r]
	return k, ok
}

// xkbKeymap is one uploadable keymap and the keycodes of the characters it carries.
type xkbKeymap struct {
	text  string
	chars map[rune]uint32
}

// buildKeymaps lays out the base keys plus the distinct characters of text, splitting across as
// many keymaps as the text keycodes require. Characters are assigned in first-use order.
func buildKeymaps(text string) ([]xkbKeymap, error) {
	var order []rune
	seen := map[rune]bool{}
	for _, r := range text {
		if textKeysymName(r) == "" {
			return nil, fmt.Errorf("wayland: character %U cannot be typed", r)
		}
		if _, base := baseRuneKeycode(r); base {
			continue
		}
		if !seen[r] {
			seen[r] = true
			order = append(order, r)
		}
	}
	free := len(xkbTextKeycodes)
	var maps []xkbKeymap
	for len(order) > 0 || len(maps) == 0 {
		n := min(len(order), free)
		maps = append(maps, renderKeymap(order[:n]))
		order = order[n:]
	}
	return maps, nil
}

func renderKeymap(chars []rune) xkbKeymap {
	type line struct {
		kc   uint32
		text string
	}
	var lines []line
	mods := map[string][]uint32{}
	for _, k := range xkbBaseKeys {
		lines = append(lines, line{k.keycode(), strings.Join(k.syms, ", ")})
		if k.modMap != "" {
			mods[k.modMap] = append(mods[k.modMap], k.keycode())
		}
	}
	km := xkbKeymap{chars: map[rune]uint32{}}
	for i, r := range chars {
		kc := xkbTextKeycodes[i]
		lines = append(lines, line{kc, textKeysymName(r)})
		km.chars[r] = kc
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].kc < lines[j].kc })

	var b strings.Builder
	b.WriteString("xkb_keymap {\n")
	fmt.Fprintf(&b, "xkb_keycodes \"fazai\" {\n minimum = %d;\n maximum = %d;\n", xkbFirstKeycode-1, xkbLastKeycode)
	for _, l := range lines {
		fmt.Fprintf(&b, " <K%d> = %d;\n", l.kc, l.kc)
	}
	b.WriteString("};\n")
	b.WriteString("xkb_types \"fazai\" { include \"complete\" };\n")
	b.WriteString("xkb_compatibility \"fazai\" { include \"complete\" };\n")
	b.WriteString("xkb_symbols \"fazai\" {\n")
	for _, l := range lines {
		fmt.Fprintf(&b, " key <K%d> { [ %s ] };\n", l.kc, l.text)
	}
	names := make([]string, 0, len(mods))
	for n := range mods {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		var ks []string
		for _, kc := range mods[n] {
			ks = append(ks, fmt.Sprintf("<K%d>", kc))
		}
		fmt.Fprintf(&b, " modifier_map %s { %s };\n", n, strings.Join(ks, ", "))
	}
	b.WriteString("};\n};\n")
	km.text = b.String()
	return km
}
