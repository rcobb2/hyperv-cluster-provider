package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5/tf5server"
	"github.com/hashicorp/terraform-plugin-mux/tf5muxserver"

	"github.com/rcobb2/hyperv-cluster-provider/internal/fwprovider"
	"github.com/rcobb2/hyperv-cluster-provider/internal/provider"
)

// Run "go generate" to format example terraform files and generate the docs for the registry/website

// If you do not have terraform installed, you can remove the formatting command, but its suggested to
// ensure the documentation is formatted properly.
//go:generate terraform fmt -recursive ./examples/

// Run the docs generation tool, check its repository for more information on how it works and how docs
// can be customized.
//go:generate go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs

var (
	// these will be set by the goreleaser configuration
	// to appropriate values for the compiled binary
	version string = "0.0.0"

	// goreleaser can also pass the specific commit if you want
	commit string = ""
)

func main() {
	var debugMode bool

	flag.BoolVar(&debugMode, "debug", false, "set to true to run the provider with support for debuggers like delve")
	flag.Parse()

	// Remove duplicated timestamp from logs to make them more readable (see: https://developer.hashicorp.com/terraform/plugin/log/writing#legacy-log-troubleshooting)
	log.SetFlags(log.Flags() &^ (log.Ldate | log.Ltime))

	ctx := context.Background()

	// Serve the upstream SDKv2 provider and our framework provider as one
	// provider over protocol 5. Their provider-level schemas must be identical.
	mux, err := tf5muxserver.NewMuxServer(ctx,
		provider.New(version, commit)().GRPCProvider,
		providerserver.NewProtocol5(fwprovider.New(version)()),
	)
	if err != nil {
		log.Fatal(err)
	}

	var serveOpts []tf5server.ServeOpt
	if debugMode {
		serveOpts = append(serveOpts, tf5server.WithManagedDebug())
	}

	err = tf5server.Serve(
		"registry.terraform.io/rcobb2/hyperv",
		func() tfprotov5.ProviderServer { return mux.ProviderServer() },
		serveOpts...,
	)
	if err != nil {
		log.Fatal(err)
	}
}
