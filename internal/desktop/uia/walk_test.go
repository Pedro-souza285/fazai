package uia

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// fakeTree is a tree of numbered elements; it counts live handles so leaks show.
type fakeTree struct {
	mu       sync.Mutex
	infos    map[int]info
	values   map[int]string
	kids     map[int][]int
	parent   map[int]int
	live     map[int]int
	badInfo  map[int]bool
	protect  map[int]bool // value reports errProtected
	valueOf  []int        // elements whose value was read
	released []int
}

func newFake() *fakeTree {
	return &fakeTree{infos: map[int]info{}, values: map[int]string{}, kids: map[int][]int{}, parent: map[int]int{},
		live: map[int]int{}, badInfo: map[int]bool{}, protect: map[int]bool{}}
}

func (f *fakeTree) add(parent, id int, n info) {
	f.infos[id] = n
	f.kids[parent] = append(f.kids[parent], id)
	f.parent[id] = parent
}

func (f *fakeTree) info(e int) (info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.badInfo[e] {
		return info{}, errors.New("gone")
	}
	n := f.infos[e]
	n.value = "" // values come only through value()
	return n, nil
}

func (f *fakeTree) value(e int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valueOf = append(f.valueOf, e)
	if f.protect[e] {
		return "", errProtected
	}
	return f.values[e], nil
}

func (f *fakeTree) firstChild(e int) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if k := f.kids[e]; len(k) > 0 {
		f.live[k[0]]++
		return k[0], true, nil
	}
	return 0, false, nil
}

func (f *fakeTree) nextSibling(e int) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sib := f.kids[f.parent[e]]
	i := slices.Index(sib, e)
	if i < 0 || i+1 >= len(sib) {
		return 0, false, nil
	}
	f.live[sib[i+1]]++
	return sib[i+1], true, nil
}

func (f *fakeTree) release(e int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live[e]--
	f.released = append(f.released, e)
}

// held returns the handles still referenced, with their counts.
func (f *fakeTree) held() map[int]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int]int{}
	for e, n := range f.live {
		if n != 0 {
			out[e] = n
		}
	}
	return out
}

func button(name string) info {
	return info{ctype: ctButton, name: name, enabled: true, focusable: true, invoke: true, toggleState: noState, expandState: noState}
}

func newWalker(f *fakeTree, maxNodes int, filter string) *walker[int] {
	return &walker[int]{t: f, maxNodes: maxNodes, maxDepth: defaultMaxDepth, maxVisits: defaultVisits, filter: filter, stop: func() error { return nil }}
}

func walk(t *testing.T, f *fakeTree, root int, maxNodes int, filter string) *walker[int] {
	t.Helper()
	w := newWalker(f, maxNodes, filter)
	f.live[root]++
	n, err := w.load(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.visit(root, n, 0, -1); err != nil {
		t.Fatal(err)
	}
	return w
}

// leaks reports handles neither released nor kept.
func leaks(f *fakeTree, w *walker[int]) []int {
	kept := map[int]bool{}
	for _, t := range w.targets {
		kept[t.el] = true
	}
	var out []int
	for e, n := range f.live {
		if (kept[e] && n != 1) || (!kept[e] && n != 0) {
			out = append(out, e)
		}
	}
	return out
}

func TestWalkPrunesLayoutAndKeepsDepth(t *testing.T) {
	f := newFake()
	f.infos[1] = info{ctype: ctWindow, name: "Editor", enabled: true}
	f.add(1, 2, info{ctype: ctPane, enabled: true}) // layout: pruned
	f.add(2, 3, button("Save"))
	f.add(2, 4, info{ctype: ctEdit, name: "Body", enabled: true, valuePattern: true, focused: true, focusable: true})
	f.values[4] = "hello"
	f.add(1, 5, info{ctype: ctText, enabled: true})                     // empty label: pruned
	f.add(1, 6, info{ctype: ctButton, name: "Hidden", offscreen: true}) // offscreen: dropped
	f.add(6, 7, button("Inside hidden"))
	w := walk(t, f, 1, 100, "")

	var got []string
	for _, n := range w.out {
		got = append(got, strings.Repeat(" ", n.Depth)+n.Role+":"+n.Name+"="+n.Value+" "+strings.Join(n.States, ",")+" ["+strings.Join(n.Actions, ",")+"]")
	}
	want := []string{
		"frame:Editor=  []",
		"  push button:Save= focusable [click]",
		"  entry:Body=hello focused,focusable,editable []",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("nodes\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if w.out[1].Parent != 0 || w.out[2].Parent != 0 {
		t.Errorf("parents %d %d, want 0 0 (the pruned pane vanishes)", w.out[1].Parent, w.out[2].Parent)
	}
	if l := leaks(f, w); len(l) > 0 {
		t.Errorf("handles leaked or over-released: %v", l)
	}
	if f.live[7] != 0 || slices.Contains(f.released, 7) {
		t.Error("the subtree of an offscreen element was read")
	}
}

func TestWalkLimitsFilterAndErrors(t *testing.T) {
	f := newFake()
	f.infos[1] = info{ctype: ctWindow, name: "List", enabled: true}
	for i := 2; i < 400; i++ {
		f.add(1, i, button("item"))
	}
	f.badInfo[3] = true
	w := walk(t, f, 1, 50, "")
	if len(w.out) != 50 {
		t.Errorf("%d nodes, want the limit 50", len(w.out))
	}
	if l := leaks(f, w); len(l) > 0 {
		t.Errorf("handles leaked: %v", l)
	}

	// maxChildren caps the children read per node even under a large node limit.
	w = walk(t, f, 1, 1000, "")
	if len(w.out) != 1+maxChildren-1 { // the bad element is one of the first maxChildren
		t.Errorf("%d nodes, want %d", len(w.out), maxChildren)
	}

	f2 := newFake()
	f2.infos[1] = info{ctype: ctWindow, name: "Dialog", enabled: true}
	f2.add(1, 2, button("OK"))
	f2.add(1, 3, button("Cancel"))
	w = walk(t, f2, 1, 100, "canc")
	if len(w.out) != 2 || w.out[1].Name != "Cancel" {
		t.Errorf("filter kept %+v", w.out)
	}
	if l := leaks(f2, w); len(l) > 0 {
		t.Errorf("handles leaked: %v", l)
	}
}

func TestWalkDepthAndVisitLimits(t *testing.T) {
	f := newFake()
	f.infos[1] = info{ctype: ctWindow, name: "Deep", enabled: true}
	for i := 2; i < 100; i++ {
		f.add(i-1, i, button("b"))
	}
	w := walk(t, f, 1, 1000, "")
	if len(w.out) != defaultMaxDepth+1 {
		t.Errorf("%d nodes, want the depth limit %d plus the root", len(w.out), defaultMaxDepth)
	}
	if l := leaks(f, w); len(l) > 0 {
		t.Errorf("handles leaked: %v", l)
	}

	w = newWalker(f, 1000, "")
	w.maxVisits = 5
	f.live = map[int]int{1: 1}
	n, _ := w.load(1)
	if err := w.visit(1, n, 0, -1); err != nil {
		t.Fatal(err)
	}
	if w.visits != 5 || len(w.out) != 6 {
		t.Errorf("visits %d nodes %d, want 5 and 6", w.visits, len(w.out))
	}
	if l := leaks(f, w); len(l) > 0 {
		t.Errorf("handles leaked: %v", l)
	}
}

// TestWalkStopsAndKeepsTargetsForRelease: a deadline mid-walk returns the error, releases every
// element not kept, and leaves the kept ones in targets for the caller to release.
func TestWalkStopsAndKeepsTargetsForRelease(t *testing.T) {
	f := newFake()
	f.infos[1] = info{ctype: ctWindow, name: "W", enabled: true}
	for i := 2; i < 20; i++ {
		f.add(1, i, info{ctype: ctPane, enabled: true})
		f.add(i, 100+i, button("x"))
	}
	stopAfter := 7
	calls := 0
	errStop := errors.New("deadline")
	w := newWalker(f, 1000, "")
	w.stop = func() error {
		calls++
		if calls > stopAfter {
			return errStop
		}
		return nil
	}
	f.live[1]++
	n, _ := w.load(1)
	if err := w.visit(1, n, 0, -1); !errors.Is(err, errStop) {
		t.Fatalf("visit = %v, want the stop error", err)
	}
	if l := leaks(f, w); len(l) > 0 {
		t.Errorf("handles leaked: %v", l)
	}
	releaseAll[int](f, w.targets)
	if h := f.held(); len(h) > 0 {
		t.Errorf("handles still held after releasing the targets: %v", h)
	}
}

// TestProtectedTextIsNeverRead: a password field's value is never requested, and one that turns
// protected at the live check shows no value either.
func TestProtectedTextIsNeverRead(t *testing.T) {
	f := newFake()
	f.infos[1] = info{ctype: ctWindow, name: "Login", enabled: true}
	f.add(1, 2, info{ctype: ctEdit, name: "Password", enabled: true, focusable: true, password: true, valuePattern: true})
	f.values[2] = "hunter2"
	f.add(1, 3, info{ctype: ctEdit, name: "PIN", enabled: true, focusable: true, valuePattern: true})
	f.values[3] = "1234"
	f.protect[3] = true
	f.add(1, 4, info{ctype: ctEdit, name: "User", enabled: true, focusable: true, valuePattern: true})
	f.values[4] = "ana"
	w := walk(t, f, 1, 100, "")
	if slices.Contains(f.valueOf, 2) {
		t.Error("the value of a password field was requested")
	}
	for _, n := range w.out {
		if n.Value == "hunter2" || n.Value == "1234" {
			t.Errorf("protected text shown: %+v", n)
		}
	}
	if len(w.out) != 4 || w.out[3].Value != "ana" {
		t.Errorf("nodes %+v, want the user name shown", w.out)
	}
	if !w.targets[2].info.password {
		t.Error("an element that reported protected text is not marked protected")
	}
	// The filter never matches protected text either.
	f.valueOf = nil
	w = walk(t, f, 1, 100, "hunter")
	if len(w.out) != 1 {
		t.Errorf("filter on protected text matched %+v", w.out)
	}
}

func TestStatesActionsAndSecrets(t *testing.T) {
	n := info{ctype: ctCheckBox, name: "Wrap", enabled: true, toggle: true, toggleState: toggleOn, expandState: noState}
	if s := n.states(); !slices.Equal(s, []string{"checked"}) || !slices.Equal(n.actions(), []string{"toggle"}) {
		t.Errorf("check box states %v actions %v", s, n.actions())
	}
	n = info{ctype: ctTreeItem, name: "src", enabled: true, expand: true, expandState: expandCollapsed, selectItem: true, toggleState: noState}
	if !slices.Equal(n.actions(), []string{"select", "expand"}) || !slices.Contains(n.states(), "collapsed") {
		t.Errorf("tree item states %v actions %v", n.states(), n.actions())
	}
	n = info{ctype: ctTreeItem, expand: true, expandState: expandLeaf}
	if len(n.actions()) != 0 {
		t.Errorf("leaf actions %v", n.actions())
	}
	n = info{ctype: ctEdit, name: "Password", enabled: true, password: true, valuePattern: true, value: "hunter2"}
	if n.shownValue() != "" {
		t.Error("a password value was shown")
	}
	n = info{ctype: ctEdit, name: "Log", enabled: false, valuePattern: true, readOnly: true, value: "x"}
	if s := n.states(); !slices.Equal(s, []string{"editable", "read-only", "disabled"}) || n.editable() {
		t.Errorf("locked entry states %v editable %v", s, n.editable())
	}
	n = info{ctype: ctTitleBar, valuePattern: true, value: "x"}
	if n.editable() {
		t.Error("a title bar is editable")
	}
	if (&info{ctype: 99999, localized: "Gizmo\x00Thing"}).role() != "gizmo thing" || (&info{ctype: 99999}).role() != "unknown" {
		t.Error("fallback roles")
	}
	if got := clean("a\x00b\n\tc\u200bd", 10); got != "a b cd" {
		t.Errorf("clean = %q", got)
	}
	if got := clean(strings.Repeat("x", 10), 5); got != "xxxx…" {
		t.Errorf("clean cut = %q", got)
	}
	if got := clean("abc", 0); got != "" {
		t.Errorf("clean with no room = %q", got)
	}
}

func TestBoundsClipToWindow(t *testing.T) {
	w := &walker[int]{clip: desktop.Rect{X: 0, Y: 0, W: 100, H: 100}}
	if r := w.bounds(desktop.Rect{X: 90, Y: 90, W: 20, H: 20}); r != (desktop.Rect{X: 90, Y: 90, W: 10, H: 10}) {
		t.Errorf("clipped %+v", r)
	}
	if r := w.bounds(desktop.Rect{X: 200, Y: 0, W: 5, H: 5}); !r.Empty() {
		t.Errorf("outside the window %+v", r)
	}
	// Negative origins (a monitor left of or above the primary) keep their sign.
	w = &walker[int]{clip: desktop.Rect{X: -1920, Y: -200, W: 800, H: 600}}
	if r := w.bounds(desktop.Rect{X: -2000, Y: -150, W: 200, H: 50}); r != (desktop.Rect{X: -1920, Y: -150, W: 120, H: 50}) {
		t.Errorf("negative origin clipped %+v", r)
	}
	if r := (&walker[int]{}).bounds(desktop.Rect{X: 5, Y: 5, W: 1, H: 1}); r != (desktop.Rect{X: 5, Y: 5, W: 1, H: 1}) {
		t.Errorf("no clip %+v", r)
	}
}
