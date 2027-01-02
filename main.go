package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/statestore"
)

// GoReleaser sets version from the release tag.
var version = "0.1.0-dev"

type gitProvider struct{ tempRoot string }

var _ provider.ProviderWithStateStores = gitProvider{}

func (gitProvider) Metadata(_ context.Context, _ provider.MetadataRequest, r *provider.MetadataResponse) {
	r.TypeName = "git"
	r.Version = version
}
func (gitProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}
func (gitProvider) Configure(context.Context, provider.ConfigureRequest, *provider.ConfigureResponse) {
}
func (gitProvider) Resources(context.Context) []func() resource.Resource       { return nil }
func (gitProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }
func (p gitProvider) StateStores(context.Context) []func() statestore.StateStore {
	return []func() statestore.StateStore{func() statestore.StateStore { return &branchStore{tempRoot: p.tempRoot} }}
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "doctor", "key", "rekey", "migrate", "import-s3":
			if err := manage(context.Background(), os.Args[1:], os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
	}
	if err := serve(); err != nil {
		log.Fatal(err)
	}
}

func serve() error {
	// Terraform can stop the provider between RPCs without sending Unlock.
	// Keep all its private repositories under one disposable process directory.
	root, err := os.MkdirTemp("", "terraform-git-provider-")
	if err != nil {
		return fmt.Errorf("cannot create provider temporary directory")
	}
	defer os.RemoveAll(root)
	return providerserver.Serve(context.Background(), func() provider.Provider { return gitProvider{tempRoot: root} },
		providerserver.ServeOpts{Address: "registry.terraform.io/tonypottera24/git"})
}
