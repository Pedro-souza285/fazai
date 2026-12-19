package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
)

// argSpec declares one tool argument. It is the single source for both the published JSON schema
// (tools/list) and the decode-time validation in Prepare: they can never drift apart.
type argSpec struct {
	name        string
	typ         string // "number", "integer", "string", "boolean", "array"
	items       string // element type for "array" ("string")
	required    bool
	nonNegative bool // for "integer": minimum 0 in schema and decode
	desc        string
}

// toolDef is one registered tool.
type toolDef struct {
	name    string
	desc    string
	args    []argSpec
	mutates bool
	// takeover makes the call refuse to run while the physical-input watcher is unhealthy even
	// though it does not mutate the desktop (overlay drawing: it must not race the takeover
	// pause that clears annotations).
	takeover bool
	// prepare validates semantics, grounds targets and returns the Prepared step and its Run.
	prepare func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error)

	// schemaJSON is precomputed by New.
	schemaJSON json.RawMessage
}

// buildSchema renders the MCP inputSchema for the tool.
func buildSchema(d *toolDef) (json.RawMessage, error) {
	props := map[string]any{}
	var req []string
	for _, a := range d.args {
		p := map[string]any{"description": a.desc}
		if a.typ == "array" {
			p["type"] = "array"
			p["items"] = map[string]any{"type": a.items}
		} else {
			p["type"] = a.typ
		}
		if a.typ == "integer" {
			if a.nonNegative {
				p["minimum"] = 0
			} else {
				p["minimum"] = math.MinInt32
			}
			p["maximum"] = math.MaxInt32
		}
		props[a.name] = p
		if a.required {
			req = append(req, a.name)
		}
	}
	s := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(req) > 0 {
		s["required"] = req
	}
	b, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("tools: %s: schema: %w", d.name, err)
	}
	return b, nil
}

// decode parses raw arguments and validates them against the spec: unknown keys, missing
// required arguments, explicit nulls and wrong types are rejected before any grounding happens.
func (d *toolDef) decode(raw json.RawMessage) (map[string]any, error) {
	m := map[string]any{}
	if len(raw) > 0 {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("tools: %s: invalid arguments: %w", d.name, err)
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("tools: %s: arguments must be a JSON object", d.name)
		}
		m = obj
	}
	known := make(map[string]argSpec, len(d.args))
	for _, a := range d.args {
		known[a.name] = a
	}
	for k, v := range m {
		if _, ok := known[k]; !ok {
			return nil, fmt.Errorf("tools: %s: unknown argument %q", d.name, k)
		}
		if v == nil {
			return nil, fmt.Errorf("tools: %s: argument %q must not be null", d.name, k)
		}
	}
	for _, a := range d.args {
		v, ok := m[a.name]
		if !ok {
			if a.required {
				return nil, fmt.Errorf("tools: %s: missing argument %q", d.name, a.name)
			}
			continue
		}
		if err := checkType(d.name, a, v); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func checkType(tool string, a argSpec, v any) error {
	bad := func() error {
		return fmt.Errorf("tools: %s: argument %q must be %s", tool, a.name, a.typ)
	}
	switch a.typ {
	case "number":
		f, ok := v.(float64)
		if !ok {
			return bad()
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("tools: %s: argument %q must be finite", tool, a.name)
		}
	case "integer":
		f, ok := v.(float64)
		if !ok || f != math.Trunc(f) || f > math.MaxInt32 || f < math.MinInt32 {
			return bad()
		}
		if a.nonNegative && f < 0 {
			return fmt.Errorf("tools: %s: argument %q must be non-negative", tool, a.name)
		}
	case "string":
		if _, ok := v.(string); !ok {
			return bad()
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return bad()
		}
	case "array":
		l, ok := v.([]any)
		if !ok {
			return bad()
		}
		for _, e := range l {
			if _, ok := e.(string); !ok {
				return fmt.Errorf("tools: %s: argument %q must be an array of strings", tool, a.name)
			}
		}
	}
	return nil
}

// Typed getters over the validated argument map; absent optional arguments return the zero value.

func argStr(a map[string]any, k string) string {
	s, _ := a[k].(string)
	return s
}

func argFloat(a map[string]any, k string) float64 {
	f, _ := a[k].(float64)
	return f
}

func argInt(a map[string]any, k string) int {
	f, _ := a[k].(float64)
	return int(f)
}

func argBool(a map[string]any, k string) bool {
	b, _ := a[k].(bool)
	return b
}

func argStrs(a map[string]any, k string) []string {
	l, _ := a[k].([]any)
	out := make([]string, 0, len(l))
	for _, e := range l {
		s, _ := e.(string)
		out = append(out, s)
	}
	return out
}

// Argument lists shared by several tools.

// pointArgs are the image-pixel coordinate and output selector of pointer tools.
func pointArgs() []argSpec {
	return []argSpec{
		{name: "x", typ: "number", required: true, desc: "Horizontal pixel coordinate in the output's last screenshot (0 = left edge)"},
		{name: "y", typ: "number", required: true, desc: "Vertical pixel coordinate in the output's last screenshot (0 = top edge)"},
		{name: "output", typ: "string", desc: "Output (monitor) name the screenshot was taken of; default: the last output captured"},
	}
}

// targetArgs are the optional marker coordinates of keyboard tools.
func targetArgs() []argSpec {
	return []argSpec{
		{name: "x", typ: "number", desc: "Optional horizontal pixel in the output's last screenshot, for the overlay marker"},
		{name: "y", typ: "number", desc: "Optional vertical pixel in the output's last screenshot, for the overlay marker"},
		{name: "output", typ: "string", desc: "Output (monitor) name the screenshot was taken of; default: the last output captured"},
	}
}

// metaArgs are the human-facing fields every mutating tool accepts.
func metaArgs() []argSpec {
	return []argSpec{
		{name: "label", typ: "string", desc: "Short human description of the target, shown to the user (e.g. the button's text: \"Send\")"},
		{name: "consequential", typ: "boolean", desc: "Set true when this action sends, deletes, buys, submits, posts or otherwise does something the user cannot trivially undo"},
		{name: "detail", typ: "string", desc: "When consequential is true, exactly what will happen (required then): the recipient and text, the item being bought, …"},
	}
}

// stepDetail builds the step's detail line: the actual payload first (the user must see the real
// effect), then the model's consequential detail appended.
func stepDetail(actual string, args map[string]any) string {
	if d := argStr(args, "detail"); d != "" {
		return actual + " — " + d
	}
	return actual
}
