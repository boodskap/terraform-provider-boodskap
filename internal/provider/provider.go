// SPDX-License-Identifier: Apache-2.0

// Package provider is the Terraform and OpenTofu provider for Boodskap.
package provider

import (
	"context"
	"net/url"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/boodskap/terraform-provider-boodskap/internal/client"
)

// New makes the provider. version is the release's, written in by the build.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &boodskap{version: version} }
}

type boodskap struct{ version string }

func (p *boodskap) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "boodskap"
	resp.Version = p.version
}

func (p *boodskap) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Keeps one Boodskap Space as code: its Things, Boards, Rules, Pages and the rest.",
		Attributes: map[string]schema.Attribute{
			"api_url": schema.StringAttribute{Optional: true, Description: "The API's address. Or the environment variable BOODSKAP_API_URL. There is no default."},
			"space":   schema.StringAttribute{Optional: true, Description: "The Space's key (ten letters) or its claimed name. Or BOODSKAP_SPACE."},
			"api_key": schema.StringAttribute{Optional: true, Sensitive: true, Description: "An API key of that Space. Or BOODSKAP_API_KEY."},
		},
	}
}

func (p *boodskap) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config struct {
		APIURL types.String `tfsdk:"api_url"`
		Space  types.String `tfsdk:"space"`
		APIKey types.String `tfsdk:"api_key"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	pick := func(value types.String, name, variable, what string) string {
		if value.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Not known yet", "The provider's "+name+" must be known before anything is planned. Say it plainly, or set "+variable+".")
			return ""
		}
		text := value.ValueString()
		if text == "" {
			text = os.Getenv(variable)
		}
		if text == "" {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Missing "+name, "Say "+what+" as "+name+" in the provider block, or set "+variable+".")
		}
		return text
	}
	apiURL := pick(config.APIURL, "api_url", "BOODSKAP_API_URL", "the API's address")
	space := pick(config.Space, "space", "BOODSKAP_SPACE", "the Space's key")
	apiKey := pick(config.APIKey, "api_key", "BOODSKAP_API_KEY", "an API key of the Space")
	if resp.Diagnostics.HasError() {
		return
	}
	if parsed, err := url.Parse(apiURL); err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		resp.Diagnostics.AddAttributeError(path.Root("api_url"), "Not an address", "api_url must be the API's address, starting with https://.")
		return
	}
	c := client.New(apiURL, space, apiKey)
	c.UserAgent = "terraform-provider-boodskap/" + p.version
	resp.ResourceData = c
	resp.DataSourceData = c
}

func (p *boodskap) Resources(context.Context) []func() resource.Resource {
	var all []func() resource.Resource
	for _, s := range specs() {
		all = append(all, func() resource.Resource { return &generic{spec: s} })
	}
	return all
}

func (p *boodskap) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{func() datasource.DataSource { return &signals{} }}
}
