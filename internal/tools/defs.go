package tools

import (
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

// toolDefs is the single registration point: order here is the tools/list order.
func toolDefs() []*toolDef {
	return []*toolDef{
		screenshotDef(),
		clickDef("click", "Clicking", "Clicked", "left click", core.PulseClick, desktop.ButtonLeft, 1,
			"Click the left button at a point. Coordinates are pixels in the output's last screenshot."),
		clickDef("double_click", "Double-clicking", "Double-clicked", "double click", core.PulseDouble, desktop.ButtonLeft, 2,
			"Double-click the left button at a point. Coordinates are pixels in the output's last screenshot."),
		clickDef("right_click", "Right-clicking", "Right-clicked", "right click", core.PulseRight, desktop.ButtonRight, 1,
			"Click the right button at a point. Coordinates are pixels in the output's last screenshot."),
		moveDef(),
		dragDef(),
		scrollDef(),
		typeTextDef(),
		pressKeysDef(),
		windowsDef(),
		focusWindowDef(),
		elementsDef(),
		clickElementDef(),
		setTextDef(),
		launchAppDef(),
		openURLDef(),
		clipboardGetDef(),
		clipboardSetDef(),
		annotateDef(),
		clearAnnotationsDef(),
		waitDef(),
		runCommandDef(),
	}
}
