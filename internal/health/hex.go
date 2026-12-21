package health

import (
	"context"
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/nathabonfim59/fazai/internal/hexapi"
)

// HexOptions configures HexProbe. The zero value checks the real Hex.
type HexOptions struct {
	// Discover reads Hex's discovery file; default hexapi.Client.Discover with auto-start off.
	Discover func(ctx context.Context) (hexapi.Info, error)
	// Dial opens and closes a TCP connection to addr; default net.Dialer with a 2 s timeout.
	Dial func(ctx context.Context, addr string) error
}

const hexDialTimeout = 2 * time.Second

// HexProbe checks that Hex's local API metadata is valid and its port accepts connections. It sends
// no HTTP request and uses no token, so it can't start a recording and says nothing about whether
// the API would accept fazai: the result reads "API socket reachable", not "authenticated".
func HexProbe(o HexOptions) Probe {
	return Probe{Checks: []Check{Hex}, Run: func(ctx context.Context) []Result {
		return []Result{checkHex(ctx, o)}
	}}
}

func hexResult(status Status, summary, fix, detail string) Result {
	return Result{Check: Hex, Required: true, Status: status, Summary: summary, Fix: fix, Detail: detail}
}

func checkHex(ctx context.Context, o HexOptions) Result {
	discover := o.Discover
	if discover == nil {
		discover = hexapi.New(hexapi.Options{DisableAutoStart: true}).Discover
	}
	dial := o.Dial
	if dial == nil {
		dial = dialTCP
	}
	info, err := discover(ctx)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return hexResult(Failed, "Hex didn't answer in time", "Check that Hex is running and not stuck.", ctx.Err().Error())
	case errors.Is(err, hexapi.ErrNotRunning):
		return hexResult(Failed, "Hex isn't running", "Start Hex, then check again.", "")
	case errors.Is(err, hexapi.ErrInvalidDiscovery):
		return hexResult(Failed, "Hex's local API file isn't valid", "Restart Hex; if it keeps happening, update Hex.", errDetail(err))
	default:
		return hexResult(Failed, "Couldn't read Hex's local API file", "Check that your user can read Hex's data folder.", errDetail(err))
	}
	if err := dial(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(info.Port))); err != nil {
		if ctx.Err() != nil {
			return hexResult(Failed, "Hex didn't answer in time", "Check that Hex is running and not stuck.", ctx.Err().Error())
		}
		return hexResult(Failed, "Hex's local API isn't answering", "Restart Hex.", err.Error())
	}
	// The discovery file is external input: its version string is not echoed.
	return hexResult(OK, "Hex API socket reachable", "", "")
}

func dialTCP(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: hexDialTimeout}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return c.Close()
}
