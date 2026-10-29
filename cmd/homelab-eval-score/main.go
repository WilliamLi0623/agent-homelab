// Command homelab-eval-score scores a model or agent run against the
// offline no-Controller scheduler evaluation datasets. It is fully offline
// and deterministic: no network, no model calls, no credentials.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/WilliamLi0623/agent-homelab/internal/evalscore"
)

func main() {
	os.Exit(run(os.Args, os.Stdout))
}

func run(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("homelab-eval-score", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	datasets := fs.String("datasets", "", "directory holding the four eval dataset JSONL files")
	results := fs.String("results", "", "results JSONL file (one object per case)")
	out := fs.String("out", "", "write JSON report to this file (default: stdout)")
	format := fs.String("format", "json", "output format: json or text")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *datasets == "" || *results == "" {
		fmt.Fprintln(os.Stderr, "homelab-eval-score: --datasets and --results are required")
		return 2
	}
	if *format != "json" && *format != "text" {
		fmt.Fprintln(os.Stderr, "homelab-eval-score: --format must be json or text")
		return 2
	}
	rep, err := evalscore.Score(*datasets, *results)
	if err != nil {
		fmt.Fprintln(os.Stderr, "homelab-eval-score:", err)
		return 2
	}
	var payload []byte
	if *format == "text" {
		payload = []byte(rep.Text())
	} else {
		payload, err = rep.JSON()
		if err != nil {
			fmt.Fprintln(os.Stderr, "homelab-eval-score:", err)
			return 2
		}
	}
	if *out != "" {
		if err := evalscore.WriteOutput(*out, payload); err != nil {
			fmt.Fprintln(os.Stderr, "homelab-eval-score:", err)
			return 2
		}
	} else if _, err := stdout.Write(payload); err != nil {
		fmt.Fprintln(os.Stderr, "homelab-eval-score:", err)
		return 2
	}
	if !rep.Pass {
		return 1
	}
	return 0
}
