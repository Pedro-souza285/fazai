//go:build fazbench

// Command fazbench runs the synthetic screenshot pipeline workload for profiling. It captures
// nothing and writes only the digest to stdout.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/nathabonfim59/fazai/internal/tools"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	out, err := tools.FazbenchPipeline(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		stop()
		os.Exit(1)
	}
	fmt.Println(out)
}
