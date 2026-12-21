// Package win32 implements fazai's desktop contracts on Windows with Win32 calls only: monitors
// and capture (Screen), top-level windows and focus (Windows), SendInput (Input).
//
// Coordinates: the process is per-monitor DPI aware (EnableDPIAwareness), so Windows reports and
// accepts physical pixels on one virtual-desktop plane. That plane is fazai's desktop layout here:
// each output's Logical rectangle is its physical rectangle, origins may be negative and Scale is
// 1. Windows has no single logical plane once monitors use different DPIs, and capture,
// hit-testing and SendInput all agree on physical pixels.
//
// Files without a _windows suffix hold the platform-neutral logic (layout, frame copies, the
// duplication cache) so it is tested on every platform; the Win32 calls live in _windows.go files.
package win32
