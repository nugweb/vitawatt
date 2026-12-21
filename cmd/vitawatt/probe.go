package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/nugweb/vitawatt/internal/probe"
)

func init() {
	register("probe", command{summary: "Run a read-only serial hardware probe", run: runProbe})
}

func runProbe(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "serial" {
		return fmt.Errorf("usage: vitawatt probe serial --port <path> [--log <file>] [--json] [--timeout 100ms]")
	}
	fs := flag.NewFlagSet("probe serial", flag.ContinueOnError)
	fs.SetOutput(stderr)
	port := fs.String("port", "", "serial device path (read-only)")
	logPath := fs.String("log", "", "file for raw TX/RX bytes")
	asJSON := fs.Bool("json", false, "print the compatibility report as JSON")
	timeout := fs.Duration("timeout", 100*time.Millisecond, "per-query timeout")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *port == "" {
		return fmt.Errorf("--port is required")
	}
	report, err := probe.Probe(ctx, probe.Options{Port: *port, LogPath: *logPath, Timeout: *timeout})
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		if _, err := io.WriteString(stdout, report.Markdown()); err != nil {
			return err
		}
	}
	if report.LogPath != "" {
		_, _ = fmt.Fprintf(stderr, "Raw TX/RX log: %s\n", report.LogPath)
	}
	return nil
}
