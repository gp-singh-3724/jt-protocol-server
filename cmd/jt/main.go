// Command jt is the single entry point for every jt-protocol-server component.
// Each component is a subcommand of one binary rather than a binary of its own,
// so that configuration loading, logging, health, and ordered shutdown are
// written once and cannot drift apart between services.
package main

import (
	"fmt"
	"os"
)

// version is set at build time via -ldflags -X main.version=<sha>.
var version = "dev"

// components names every subcommand and the phase it arrives in. Unimplemented
// entries are listed rather than hidden so that `jt` documents the shape of the
// system as it is being built.
var components = []struct {
	name, phase, summary string
}{
	{"gateway", "", "terminate JT/T 808 connections, decode, publish events"},
	{"worker", "2", "consume events into ClickHouse and Postgres"},
	{"api", "3", "REST and WebSocket surface for the console"},
	{"console", "3", "operator UI: fleet map, device detail, wire tap"},
	{"sim", "", "drive synthetic devices against a gateway"},
	{"media", "", "JT/T 1078 ingest and frame relay"},
	{"ftp-ingest", "", "receive 0x9206 file uploads into object storage"},
	{"attach-ingest", "6", "receive active-safety alarm attachments"},
	{"smsgw", "3", "dispatch SMS commands via the carrier API"},
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	switch cmd := os.Args[1]; cmd {
	case "version", "-v", "--version":
		fmt.Println(version)
	case "help", "-h", "--help":
		usage()
	case "gateway":
		fail(runGateway(os.Args[2:]))
	case "sim":
		fail(runSim(os.Args[2:]))
	case "media":
		fail(runMedia(os.Args[2:]))
	case "ftp-ingest":
		fail(runFTPIngest(os.Args[2:]))
	default:
		for _, c := range components {
			if c.name == cmd {
				fmt.Fprintf(os.Stderr, "jt %s: not implemented yet — arrives in phase %s.\n", c.name, c.phase)
				os.Exit(1)
			}
		}
		fmt.Fprintf(os.Stderr, "jt: unknown command %q\n\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, "jt %s — fleet telematics for JT/T 808 and JT/T 1078 devices\n\n", version)
	fmt.Fprintln(os.Stderr, "usage: jt <component> [flags]")
	fmt.Fprintln(os.Stderr, "\ncomponents:")
	for _, c := range components {
		status := "available"
		if c.phase != "" {
			status = "phase " + c.phase
		}
		fmt.Fprintf(os.Stderr, "  %-14s %-58s (%s)\n", c.name, c.summary, status)
	}
	fmt.Fprintln(os.Stderr, "\n  version        print the build version")
}

// fail reports an error and exits non-zero.
func fail(err error) {
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "jt:", err)
	os.Exit(1)
}
