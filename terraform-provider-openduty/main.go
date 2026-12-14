// Command terraform-provider-openduty is the Terraform provider for OpenDuty. It talks to the documented REST API
// and nothing else: it imports no OpenDuty server code and needs no database access.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/openduty/openduty/terraform-provider-openduty/internal/provider"
)

// version is set at build time.
var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run under a debugger")
	flag.Parse()
	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/openduty/openduty",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
