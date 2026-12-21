package win32

import "context"

// capabilityProbe is what ProbeCapabilities may ask of Windows. It has no way to send input or
// return pixels: probing never injects and keeps no capture.
type capabilityProbe interface {
	// inputDesktop fails unless the process runs on the desktop that receives input (not a
	// service session, the secure desktop or a locked session).
	inputDesktop() error
	// captureSample reads one pixel of a monitor and discards it.
	captureSample() error
}

func probeCapabilities(ctx context.Context, p capabilityProbe) (input, capture error) {
	if err := ctx.Err(); err != nil {
		return err, err
	}
	input = p.inputDesktop()
	if err := ctx.Err(); err != nil {
		return input, err
	}
	return input, p.captureSample()
}
