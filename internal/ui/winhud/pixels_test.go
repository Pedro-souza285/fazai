package winhud

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// Helpers shared by the portable painter tests (fake glyphs) and the native ones (GDI glyphs):
// fixtures, pixel contrast by element and review frames.

// testWorkAreas are an 800×600 console (the EC2 basic display adapter) and a typical 1080p
// desktop less its taskbar, in device pixels.
var testWorkAreas = map[string]pxRect{"800x600": {0, 0, 800, 600}, "1080p": {0, 0, 1920, 1040}}

// localizedViews are long pt-BR and de-DE content. They are test fixtures, not product copy:
// the copybook is English, so only dictation, replies, questions and errors are localized,
// which is what reaches the HUD in another language.
func localizedViews() map[string]hudmodel.View {
	pt := hudmodel.View{Visible: true, State: core.StateWaiting, HasApproval: true,
		Approval: hudmodel.Approval{
			ID:     "pt-1",
			Title:  "Enviar o e-mail para a Ana com o relatório de despesas atualizado e a planilha de reembolso",
			Risk:   "Envia uma mensagem em seu nome para um destinatário externo",
			Detail: "para: ana.souza@exemplo.com.br\nassunto: Relatório de despesas — dezembro\nanexo: C:\\Users\\Usuário\\Documentos\\Relatórios\\despesas-dezembro-versão-final.xlsx",
		}}
	de := hudmodel.View{Visible: true, State: core.StateWaiting, HasApproval: true,
		Approval: hudmodel.Approval{
			ID:     "de-1",
			Title:  "Die E-Mail mit der aktualisierten Spesenabrechnung an die Rechnungsprüfungsausschussvorsitzende senden",
			Risk:   "Sendet eine Nachricht in Ihrem Namen an einen externen Empfänger",
			Detail: "Send-MailMessage -To 'anna.schmidt@beispiel.de' -Subject 'Spesenabrechnung Dezember' -Attachments 'C:\\Benutzer\\Übersicht\\Spesenabrechnung-Dezember-endgültig.xlsx'",
		}}
	return map[string]hudmodel.View{
		"pt-BR-listening": {Visible: true, State: core.StateListening, Yolo: true,
			Stable: "abre o navegador e procura as passagens mais baratas para Florianópolis na", Tentative: "próxima sexta-feira"},
		"pt-BR-approval": pt,
		"pt-BR-done": {Visible: true, State: core.StateDone, AssistantComplete: true,
			AssistantMessage: "Pronto: salvei o arquivo em Documentos e compartilhei o link com a equipe de operações financeiras."},
		"de-DE-acting": {Visible: true, State: core.StateActing, Yolo: true, HasStep: true, StepCount: 12,
			Step: hudmodel.Step{ID: "s12", Title: "Klicke auf „Änderungen übernehmen“ im Dialogfeld Datenschutzeinstellungen"}},
		"de-DE-approval": de,
		"de-DE-error": {Visible: true, State: core.StateError,
			Error: "Die Verbindung zum Anmeldedienst wurde unerwartet unterbrochen; bitte erneut anmelden"},
		"de-DE-paused": {Visible: true, State: core.StatePaused, Yolo: true,
			Reason: "Die Maus wurde bewegt, während fazai eine Eingabe ausgeführt hat"},
	}
}

// longDecisionViews are decisions of several pages on every test work area: localized prose, a
// command with tabs, blank lines and lines that wrap, and prose that is itself long.
func longDecisionViews() map[string]hudmodel.View {
	vs := localizedViews()
	pt, de := vs["pt-BR-approval"], vs["de-DE-approval"]
	pt.Approval.Detail = strings.Repeat("cp  C:\\Usuários\\Ana\\relatório-de-despesas-versão-final.xlsx  D:\\cópias\n\tverificar\t--tudo\n\n", 40)
	de.Approval.Title = strings.Repeat(de.Approval.Title+" ", 30)
	de.Approval.Detail = strings.Repeat(de.Approval.Detail+"\r\n", 20)
	de.Yolo = true
	pt.Notice = "Yolo mode can be turned on when fazai is idle." // a refusal beside a full page
	return map[string]hudmodel.View{"pt-BR-pages": pt, "de-DE-pages": de}
}

// walkPages reads a long decision through the painter as the loop does: each page is prepared,
// visited, reported on screen and turned, until Allow is offered.
func walkPages(t testing.TB, p *painter, v hudmodel.View, b Bounds, visit func(*Frame)) {
	t.Helper()
	prepareOK(t, p, v, b)
	for range 1000 {
		f := p.current()
		visit(f)
		if _, ok := button(*f, ActionAllow); ok {
			return
		}
		all := p.markPresented(f)
		if next, ok := button(*f, ActionNext); ok {
			if all || !p.turnPage(next.Target) {
				t.Fatalf("page %d: all read %v, or Next refused", f.Page, all)
			}
		} else if !all {
			t.Fatalf("page %d is the last and was on screen, but Allow is not due", f.Page)
		}
		prepareOK(t, p, v, b)
	}
	t.Fatal("the decision never ends")
}

// checkPages walks a long decision, checks every page and measures the painted pixels of the
// first two and of the last with its Allow.
func checkPages(t *testing.T, name string, p *painter, v hudmodel.View, b Bounds, seen map[string]bool, review func(page string, c *canvas)) {
	t.Helper()
	last := 0
	walkPages(t, p, v, b, func(f *Frame) {
		id := fmt.Sprintf("%s page %d", name, f.Page)
		if f.Page == 0 || !f.Complete {
			t.Fatalf("%s: not a page of a whole decision (complete %v)", id, f.Complete)
		}
		if f.H != b.H {
			t.Errorf("%s: %d high, want the work area's %d", id, f.H, b.H)
		}
		checkFrame(t, id, *f, p.text)
		if v.Notice != "" && !hasText(*f, v.Notice) {
			t.Errorf("%s: the notice is not shown whole: %q", id, texts(*f))
		}
		last = f.Page
		_, ok := button(*f, ActionAllow)
		if !ok && f.Page > 2 {
			return // the pages between look alike: their pixels are not measured again
		}
		paint := paintFor(t, p)
		rest := paint(Target{})
		checkPainted(t, id, f, p.sc, rest)
		checkContrast(t, id, f, measureFrame(f, p.sc, paint), seen)
		state := ""
		if ok {
			state = "-allow"
		}
		review(fmt.Sprintf("page%d%s", f.Page, state), rest)
	})
	if last < 2 {
		t.Errorf("%s: only %d page", name, last)
	}
}

// testViews are every state with and without Yolo, plus the localized fixtures.
func testViews() map[string]hudmodel.View {
	vs := localizedViews()
	for _, st := range allStates {
		for _, yolo := range []bool{false, true} {
			v := fullView(st)
			v.Yolo = yolo
			vs[fmt.Sprintf("%v-yolo-%v", st, yolo)] = v
		}
	}
	return vs
}

// nrgbaAt reads an opaque pixel as a color. Every measured pixel lies on the opaque plate.
func nrgbaAt(c *canvas, x, y int) color.NRGBA {
	p := pixelAt(c, x, y)
	return color.NRGBA{R: p[2], G: p[1], B: p[0], A: p[3]}
}

// inkContrast measures text drawn in r: the background is the commonest pixel, the ink the
// pixel of highest contrast against it, so the ratio is that of the fully covered glyph pixels
// a reader sees, not of antialiased edges.
func inkContrast(c *canvas, r pxRect) (fg, bg color.NRGBA, ratio float64) {
	r = r.intersect(c.bounds())
	counts := map[color.NRGBA]int{}
	for y := r.y0; y < r.y1; y++ {
		for x := r.x0; x < r.x1; x++ {
			counts[nrgbaAt(c, x, y)]++
		}
	}
	n := -1
	for col, k := range counts {
		if k > n || (k == n && luminanceKey(col) < luminanceKey(bg)) {
			bg, n = col, k
		}
	}
	ratio = 1
	for col := range counts {
		if q := uitest.ContrastRatio(col, bg); q > ratio || (q == ratio && luminanceKey(col) > luminanceKey(fg)) {
			fg, ratio = col, q
		}
	}
	return fg, bg, ratio
}

// luminanceKey orders colors deterministically when counts tie.
func luminanceKey(c color.NRGBA) uint32 { return uint32(c.R)<<16 | uint32(c.G)<<8 | uint32(c.B) }

// measured is one named element's contrast on rendered pixels.
type measured struct {
	element, role string
	fg, bg        color.NRGBA
	ratio, min    float64
}

func (m measured) String() string {
	return fmt.Sprintf("%s (%s) #%02x%02x%02x on #%02x%02x%02x = %.2f:1 (min %.1f)",
		m.element, m.role, m.fg.R, m.fg.G, m.fg.B, m.bg.R, m.bg.G, m.bg.B, m.ratio, m.min)
}

// textElement names a line by its place and role in the capsule.
func textElement(f *Frame, tx Text) string {
	switch {
	case tx.S == yoloLabel && tx.Font == FontMeta:
		return "Yolo marker on plate"
	case tx.Font == FontMono:
		return "command on inset"
	case tx.Font == FontTentative:
		return "tentative words on plate"
	case tx.Font == FontBody:
		return "reply on plate"
	case tx.Font == FontMeta && tx.Box.Y == layout.Border:
		return "step counter on plate"
	case tx.Font == FontMeta && f.Page > 0 && tx.S == copybook.PageN(f.Page):
		return "page number on plate"
	case tx.Font == FontMeta:
		return "risk or notice on plate"
	case tx.Box.Y == layout.Border:
		return "status label or live words on plate"
	}
	return "decision title, error or reason on plate"
}

// Roles: text against its fill, components (marks a user must see) against theirs, and the
// hairline, decoration that carries no meaning and is not asked for contrast (as
// style.TestWindowHairlineIsDecorative rules for the window); it is measured for the record.
const (
	roleText       = "text"
	roleComponent  = "component"
	roleDecoration = "decoration"
)

// measureFrame measures every element the painter drew: each line, a cut mark included, and
// each button label at rest and hovered (text, uitest.MinTextContrast), the status dot and
// continuation marks (components, uitest.MinComponentContrast) and the hairline (decoration,
// recorded only). paintInto paints the prepared frame with a hover.
func measureFrame(f *Frame, sc scale, paintInto func(Target) *canvas) []measured {
	var out []measured
	rest := paintInto(Target{})
	top := sc.dev(layout.Border) + 1
	hair, plate := nrgbaAt(rest, rest.w/2, 0), nrgbaAt(rest, rest.w/2, top)
	out = append(out, measured{"hairline on plate", roleDecoration, hair, plate, uitest.ContrastRatio(hair, plate), 0})
	for _, tx := range f.Texts {
		if strings.TrimSpace(tx.S) == "" {
			continue
		}
		fg, bg, q := inkContrast(rest, sc.rect(tx.Box))
		name := textElement(f, tx)
		if strings.TrimSpace(tx.S) == ellipsis {
			name = "cut mark (" + name + ")"
		}
		out = append(out, measured{name, roleText, fg, bg, q, uitest.MinTextContrast})
		if tx.Continued {
			m := sc.rect(continuedMark(tx.Box))
			fg := nrgbaAt(rest, (m.x0+m.x1)/2, (m.y0+m.y1)/2)
			bg := nrgbaAt(rest, sc.dev(tx.Box.X)-1, (m.y0+m.y1)/2) // the inset between mark and text
			out = append(out, measured{"continuation mark on inset", roleComponent, fg, bg, uitest.ContrastRatio(fg, bg), uitest.MinComponentContrast})
		}
	}
	if !f.Dot.Empty() {
		d := sc.rect(f.Dot)
		fg := nrgbaAt(rest, (d.x0+d.x1)/2, (d.y0+d.y1)/2)
		bg := nrgbaAt(rest, d.x0-2, (d.y0+d.y1)/2) // the plate in the row inset
		out = append(out, measured{"status dot on plate", roleComponent, fg, bg, uitest.ContrastRatio(fg, bg), uitest.MinComponentContrast})
	}
	for _, b := range f.Buttons {
		kind := "button"
		if b.Primary {
			kind = "primary button"
		}
		for _, hover := range []bool{false, true} {
			c, state := rest, "at rest"
			if hover {
				c, state = paintInto(b.Target), "hovered"
			}
			fg, bg, q := inkContrast(c, sc.rect(b.Label.Box))
			out = append(out, measured{fmt.Sprintf("%s label on fill %s", kind, state), roleText, fg, bg, q, uitest.MinTextContrast})
		}
	}
	return out
}

// measurements is how many elements measureFrame must report for f: a missing one is a test
// failure, not a silent pass.
func measurements(f *Frame) int {
	n := 1 + 2*len(f.Buttons) // the hairline, each label at rest and hovered
	for _, tx := range f.Texts {
		if strings.TrimSpace(tx.S) != "" {
			n++
		}
		if tx.Continued && strings.TrimSpace(tx.S) != "" {
			n++
		}
	}
	if !f.Dot.Empty() {
		n++
	}
	return n
}

// checkContrast fails every measurement below its minimum and any element left unmeasured,
// and logs each distinct measurement once.
func checkContrast(t *testing.T, name string, f *Frame, ms []measured, seen map[string]bool) {
	t.Helper()
	if want := measurements(f); len(ms) != want {
		t.Errorf("%s: %d elements measured, want %d", name, len(ms), want)
	}
	for _, m := range ms {
		if m.ratio < m.min {
			t.Errorf("%s: %s", name, m)
		}
		if k := m.String(); !seen[k] {
			seen[k] = true
			t.Logf("contrast %s (first in %s)", m, name)
		}
	}
}

// paintFor paints p's prepared frame into a fresh destination sized with fit.
func paintFor(t testing.TB, p *painter) func(Target) *canvas {
	return func(h Target) *canvas {
		t.Helper()
		var c canvas
		if err := p.fit(&c); err != nil {
			t.Fatal(err)
		}
		if err := p.paint(&c, h); err != nil {
			t.Fatal(err)
		}
		return &c
	}
}

// checkPainted asserts what every painted capsule shows: transparent outer corners, an opaque
// plate, premultiplied pixels and ink in every line's box, the Yolo marker's included.
func checkPainted(t *testing.T, name string, f *Frame, sc scale, c *canvas) {
	t.Helper()
	if c.w != sc.dev(f.W) || c.h != sc.dev(f.H) {
		t.Fatalf("%s: painted %d×%d, frame is %d×%d device pixels", name, c.w, c.h, sc.dev(f.W), sc.dev(f.H))
	}
	premultiplied(t, name, c)
	if a := pixelAt(c, 0, 0)[3]; a != 0 {
		t.Errorf("%s: outer corner alpha %d", name, a)
	}
	if a := pixelAt(c, c.w/2, sc.dev(layout.Border)+1)[3]; a != 0xff {
		t.Errorf("%s: plate alpha %d", name, a)
	}
	for _, tx := range f.Texts {
		if strings.TrimSpace(tx.S) == "" {
			continue
		}
		if _, _, q := inkContrast(c, sc.rect(tx.Box)); q <= 1 {
			t.Errorf("%s: line %q drew nothing", name, tx.S)
		}
	}
}

const reviewEnv = "FAZAI_HUD_REVIEW"

// emitReview prints a synthetic frame for visual review when FAZAI_HUD_REVIEW=1: the capsule
// over mid-gray, 8 device pixels of margin, as a uitest PNG block on stdout (run go test -v).
// Nothing is written to disk; uitest.Extract turns a saved log into PNGs. Frames are rendered
// from fixtures only, never from a screen.
func emitReview(t *testing.T, scene string, dpi int, c *canvas) {
	t.Helper()
	if os.Getenv(reviewEnv) != "1" || c.w == 0 {
		return
	}
	const pad, gray = 8, 0x70
	img := image.NewNRGBA(image.Rect(0, 0, c.w+2*pad, c.h+2*pad))
	for i := range img.Pix {
		img.Pix[i] = gray
		if i%4 == 3 {
			img.Pix[i] = 0xff
		}
	}
	for y := range c.h {
		for x := range c.w {
			p := pixelAt(c, x, y)
			inv := 0xff - uint32(p[3])
			d := img.PixOffset(x+pad, y+pad)
			img.Pix[d] = uint8(uint32(p[2]) + div255(gray*inv))
			img.Pix[d+1] = uint8(uint32(p[1]) + div255(gray*inv))
			img.Pix[d+2] = uint8(uint32(p[0]) + div255(gray*inv))
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, scene)
	fmt.Printf("%sscene=%s output=dpi%d scale=%d\n%s\n%s\n", uitest.BeginMarker, safe, dpi,
		(dpi+baseDPI-1)/baseDPI, base64.StdEncoding.EncodeToString(buf.Bytes()), uitest.EndMarker)
}
