// Command jt is the single entry point for every jt-protocol-server component.
// Each component is a subcommand of one binary rather than a binary of its own,
// so that configuration loading, logging, health, and ordered shutdown are
// written once and cannot drift apart between services.
package main

import (
	"fmt"
	"os"
)

// clickhousePasswordEnv names the environment variable holding the ClickHouse
// password.
//
// An environment variable rather than a flag, because a flag is visible in
// `ps` output to every user on the machine and ends up in shell history and
// process listings. Postgres takes its credentials inside a DSN for the same
// reason it always has, and that DSN has the same exposure — which is worth
// fixing separately and is not worth making worse here.
const clickhousePasswordEnv = "JT_CLICKHOUSE_PASSWORD" //nolint:gosec // G101: an env var name, not a credential

// version is set at build time via -ldflags -X main.version=<sha>.
var version = "dev"

// components names every subcommand. Entries that do not exist yet are listed
// rather than hidden, so that `jt` documents the shape of the whole system and
// is honest about which parts of it are real.
var components = []struct {
	name, note, summary string
}{
	{"gateway", "", "terminate JT/T 808 connections, decode, publish events"},
	{"sim", "", "drive synthetic devices against a gateway"},
	{"media", "", "JT/T 1078 ingest and frame relay"},
	{"ftp-ingest", "", "receive 0x9206 file uploads into object storage"},
	{"attach-ingest", "", "receive active-safety alarm attachments"},
	{"worker", "", "consume events into ClickHouse and Postgres"},
	{"api", "", "REST and event-stream surface for the console"},
	{"console", "", "operator UI: fleet map, device detail, wire tap"},
	{"smsgw", "renders only; no carrier", "render out-of-band SMS commands for a device"},
	{"stack", "", "run every component locally against make dev's backing services"},
	{"loadtest", "", "drive load at a gateway and judge the result against numeric criteria"},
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
	case "attach-ingest":
		fail(runAttachIngest(os.Args[2:]))
	case "worker":
		fail(runWorker(os.Args[2:]))
	case "api":
		fail(runAPI(os.Args[2:]))
	case "console":
		fail(runConsole(os.Args[2:]))
	case "stack":
		fail(runStack(os.Args[2:]))
	case "loadtest":
		fail(runLoadTest(os.Args[2:]))
	case "smsgw":
		fail(runSMSGateway(os.Args[2:]))
	default:
		for _, c := range components {
			if c.name == cmd {
				fmt.Fprintf(os.Stderr, "jt %s: %s — see docs/README.md for what remains.\n", c.name, c.note)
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
		if c.note != "" {
			status = c.note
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
