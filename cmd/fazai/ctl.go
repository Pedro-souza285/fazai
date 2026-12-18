package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/ipc"
)

func runCtl(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("ctl needs a command\n\n%s", usage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := ipc.Dial(ctx, "")
	if err != nil {
		return err
	}
	defer c.Close()
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "talk":
		action := ""
		if len(rest) > 0 {
			action = rest[0]
		}
		return c.Call(ctx, "ctl.talk", map[string]string{"Action": action}, nil)
	case "ask":
		return c.Call(ctx, "ctl.ask", map[string]string{"Text": strings.Join(rest, " ")}, nil)
	case "cancel", "resume", "new", "approve", "deny":
		return c.Call(ctx, "ctl."+cmd, nil, nil)
	case "show":
		what := ""
		if len(rest) > 0 {
			what = rest[0]
		}
		return c.Call(ctx, "ctl.show", map[string]string{"What": what}, nil)
	case "status":
		var out json.RawMessage
		if err := c.Call(ctx, "ctl.status", nil, &out); err != nil {
			return err
		}
		_, err := fmt.Fprintln(os.Stdout, string(out))
		return err
	}
	return fmt.Errorf("unknown ctl command %q\n\n%s", cmd, usage)
}
