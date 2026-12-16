package main

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"time"

	"github.com/openduty/openduty/incidentverify"
)

func runVerifyIncident(args []string, out io.Writer) int {
	f := flag.NewFlagSet("verify-incident", flag.ContinueOnError)
	trust := f.String("trust", "", "independently authenticated key snapshot file")
	network := f.String("network", "", "expected network")
	now := f.Int64("at", time.Now().Unix(), "verification time in Unix seconds")
	write := func(result incidentverify.Result) int {
		if json.NewEncoder(out).Encode(result) != nil {
			return 2
		}
		if result.Code == "ok" {
			return 0
		}
		return 1
	}
	if err := f.Parse(args); err != nil || *trust == "" || *network == "" || f.NArg() == 0 {
		if err == flag.ErrHelp {
			return 0
		}
		return write(incidentverify.Result{Code: "invalid_arguments"})
	}
	b, err := os.ReadFile(*trust)
	var snapshot incidentverify.Snapshot
	if err != nil || json.Unmarshal(b, &snapshot) != nil {
		return write(incidentverify.Result{Code: "invalid_trust"})
	}
	var history [][]byte
	for _, path := range f.Args() {
		raw, err := os.ReadFile(path)
		if err != nil {
			return write(incidentverify.Result{Code: "read_error"})
		}
		history = append(history, raw)
	}
	return write(incidentverify.Verify(snapshot, *network, *now, history...))
}
