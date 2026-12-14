// SPDX-License-Identifier: Apache-2.0

// The Terraform and OpenTofu provider for Boodskap.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/boodskap/terraform-provider-boodskap/internal/provider"
)

// version is written in by the release build.
var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run so that a debugger can attach")
	flag.Parse()

	// Both registries name a provider the same way after their own host; the tool that starts
	// this program does not ask it for the address unless a debugger is attached.
	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/boodskap/boodskap",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err.Error())
	}
}
