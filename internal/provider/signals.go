// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"net/url"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/boodskap/terraform-provider-boodskap/internal/client"
)

// signals is the data source boodskap_signals: the Signals of one Thing.
// Their values are left out on purpose: they change with every message, and a plan should not.
type signals struct{ client *client.Client }

var signalType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"name":       types.StringType,
	"type":       types.StringType,
	"unit":       types.StringType,
	"label":      types.StringType,
	"calculated": types.BoolType,
}}

func (d *signals) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_signals"
}

func (d *signals) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The Signals of a Thing: each kind of value it sends, detected automatically.",
		Attributes: map[string]schema.Attribute{
			"thing": schema.StringAttribute{Required: true, Description: "The Thing's name."},
			"names": schema.ListAttribute{Computed: true, ElementType: types.StringType, Description: "The names of its Signals, in the API's order."},
			"signals": schema.ListNestedAttribute{
				Computed:    true,
				Description: "Its Signals.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"name":       schema.StringAttribute{Computed: true, Description: "The Signal's name."},
					"type":       schema.StringAttribute{Computed: true, Description: "number, boolean, text, location or time."},
					"unit":       schema.StringAttribute{Computed: true, Description: "Its unit, when it has one."},
					"label":      schema.StringAttribute{Computed: true, Description: "Its friendly name, when it has one."},
					"calculated": schema.BoolAttribute{Computed: true, Description: "Whether it is worked out by a formula."},
				}},
			},
		},
	}
}

func (d *signals) Configure(_ context.Context, req datasource.ConfigureRequest, _ *datasource.ConfigureResponse) {
	if c, ok := req.ProviderData.(*client.Client); ok {
		d.client = c
	}
}

func (d *signals) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data struct {
		Thing   types.String `tfsdk:"thing"`
		Names   types.List   `tfsdk:"names"`
		Signals types.List   `tfsdk:"signals"`
	}
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	items, err := d.client.List(ctx, "/things/"+url.PathEscape(data.Thing.ValueString())+"/signals", url.Values{"limit": {"200"}})
	if err != nil {
		problem(&resp.Diagnostics, "The Thing's Signals could not be read", err)
		return
	}
	text := func(v any) types.String {
		if s, ok := v.(string); ok {
			return types.StringValue(s)
		}
		return types.StringNull()
	}
	names := make([]attr.Value, 0, len(items))
	objects := make([]attr.Value, 0, len(items))
	for _, item := range items {
		calculated, _ := item["calculated"].(string)
		object, diags := types.ObjectValue(signalType.AttrTypes, map[string]attr.Value{
			"name":       text(item["name"]),
			"type":       text(item["type"]),
			"unit":       text(item["unit"]),
			"label":      text(item["label"]),
			"calculated": types.BoolValue(calculated != ""),
		})
		resp.Diagnostics.Append(diags...)
		names = append(names, text(item["name"]))
		objects = append(objects, object)
	}
	var diags = resp.Diagnostics
	data.Names, diags = types.ListValue(types.StringType, names)
	resp.Diagnostics.Append(diags...)
	data.Signals, diags = types.ListValue(signalType, objects)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
