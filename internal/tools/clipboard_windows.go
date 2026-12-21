package tools

import (
	"context"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

func clipboardGetDef() *toolDef {
	return &toolDef{
		name: "clipboard_get",
		desc: clipboardGetDesc,
		prepare: func(r *Registry, _ context.Context, _ map[string]any) (Prepared, error) {
			step := core.Step{Tool: "clipboard_get", Title: "Reading the clipboard"}
			gen := r.generation()
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				text, dropped, err := r.clipboardRead(ctx)
				if err != nil {
					return mcp.CallResult{}, err
				}
				return clipboardGetResult(text, dropped), nil
			}}, nil
		},
	}
}

func clipboardSetDef() *toolDef {
	return &toolDef{
		name: "clipboard_set",
		desc: clipboardSetDesc,
		args: append([]argSpec{
			{name: "text", typ: "string", required: true, desc: "The text to put on the clipboard"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			text := argStr(args, "text")
			if err := checkClipboardText(text); err != nil {
				return Prepared{}, err
			}
			gen := r.generation()
			step := core.Step{Tool: "clipboard_set", Title: "Copying to the clipboard", Detail: stepDetail(clipboardSetDetail(text), args)}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.clipboardWrite(ctx, text); err != nil {
					return mcp.CallResult{}, err
				}
				return clipboardSetResult(text), nil
			}}, nil
		},
	}
}
