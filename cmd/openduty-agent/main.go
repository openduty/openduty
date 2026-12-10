// Command openduty-agent executes checks from a vantage point. It connects
// outbound only and never touches the database.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/openduty/openduty/internal/version"
)

func main() {
	server := flag.String("server", "", "core base URL")
	token := flag.String("token", "", "enrolment token")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.Version)
		return
	}
	if *server == "" || *token == "" {
		fmt.Fprintln(os.Stderr, "openduty-agent: --server and --token are required")
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "openduty-agent %s starting\n", version.Version)
	// TODO(M3): enrol, receive assignments, run checks.
}
