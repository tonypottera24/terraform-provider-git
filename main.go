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

type gitProvider struct{}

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
func (gitProvider) StateStores(context.Context) []func() statestore.StateStore {
	return []func() statestore.StateStore{func() statestore.StateStore { return &branchStore{} }}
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
	err := providerserver.Serve(context.Background(), func() provider.Provider { return gitProvider{} },
		providerserver.ServeOpts{Address: "registry.terraform.io/tonypottera24/git"})
	if err != nil {
		log.Fatal(err)
	}
}
