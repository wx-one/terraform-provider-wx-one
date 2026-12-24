// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Ensure the implementation satisfies the expected interfaces.
var (
	_ resource.Resource                = &networkResource{}
	_ resource.ResourceWithConfigure   = &networkResource{}
	_ resource.ResourceWithImportState = &networkResource{}
)

// NewNetworkResource is a helper function to simplify the provider implementation.
func NewNetworkResource() resource.Resource {
	return &networkResource{}
}

// networkResource is the resource implementation.
type networkResource struct {
	wxOneClients *WxOneClients
}

// Metadata returns the resource type name.
func (r *networkResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network"
}

// Schema defines the schema for the resource.
func (r *networkResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a network.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "ID of the network in UUID format.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Description: "Name of the network.",
				Required:    true,
			},
			"availability_zone": schema.StringAttribute{
				Description: "Availability zone of the network.",
				Required:    true,
				Validators: []validator.String{
					stringvalidator.OneOf("wx_dus_1"),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"project_id": schema.StringAttribute{
				Description: "Project id of the network.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"subnets": schema.ListNestedAttribute{
				Required: true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							Description: "ID of the subnet.",
							Computed:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.UseStateForUnknown(),
							},
						},
						"name": schema.StringAttribute{
							Description: "Name of the subnet.",
							Required:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.RequiresReplace(),
							},
						},
						"ip_version": schema.StringAttribute{
							Description: "IP Version of the subnet.",
							Required:    true,
							Validators: []validator.String{
								stringvalidator.OneOf("IPv4"),
							},
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.RequiresReplace(),
							},
						},
						"cidr": schema.StringAttribute{
							Description: "CIDR of the subnet.",
							Required:    true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.RequiresReplace(),
							},
						},
					},
				},
			},
		},
	}
}

type networkResourceModel struct {
	ID               types.String  `tfsdk:"id"`
	Name             types.String  `tfsdk:"name"`
	AvailabilityZone types.String  `tfsdk:"availability_zone"`
	ProjectID        types.String  `tfsdk:"project_id"`
	Subnets          []subnetModel `tfsdk:"subnets"`
}

type subnetModel struct {
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	IPVersion types.String `tfsdk:"ip_version"`
	CIDR      types.String `tfsdk:"cidr"`
}

func newSubnetModel(id, name string, ipVersion *string, cidr string) subnetModel {
	version := "IPv4"
	if strings.Contains(cidr, ":") {
		version = "IPv6"
	} else if ipVersion != nil {
		version = *ipVersion
	}

	return subnetModel{
		ID:        types.StringValue(id),
		Name:      types.StringValue(name),
		IPVersion: types.StringValue(version),
		CIDR:      types.StringValue(cidr),
	}
}

// orderSubnets returns the subnets of the API in the order of the known ones:
// the API returns them in no particular order, and a subnet at another place
// of the list would replace the network. Subnets that are not known follow at
// the end. The IPv6 subnet is left out, the platform assigns it and it is
// never part of the configuration.
func orderSubnets(known, subnets []subnetModel) []subnetModel {
	rest := slices.DeleteFunc(slices.Clone(subnets), func(s subnetModel) bool {
		return s.IPVersion.ValueString() == "IPv6"
	})
	ordered := make([]subnetModel, 0, len(rest))

	for _, k := range known {
		for _, same := range []func(subnetModel) bool{
			func(s subnetModel) bool { return s.ID.Equal(k.ID) },
			func(s subnetModel) bool { return s.Name.Equal(k.Name) && s.CIDR.Equal(k.CIDR) },
			func(s subnetModel) bool { return s.CIDR.Equal(k.CIDR) },
			func(s subnetModel) bool { return s.Name.Equal(k.Name) },
		} {
			if i := slices.IndexFunc(rest, same); i >= 0 {
				ordered = append(ordered, rest[i])
				rest = slices.Delete(rest, i, i+1)
				break
			}
		}
	}

	return append(ordered, rest...)
}

// Configure adds the provider configured client to the resource.
func (r *networkResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	// Add a nil check when handling ProviderData because Terraform
	// sets that data after it calls the ConfigureProvider RPC.
	if req.ProviderData == nil {
		return
	}

	wxOneClients, ok := req.ProviderData.(*WxOneClients)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf("Expected *WxOneClients, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)

		return
	}

	r.wxOneClients = wxOneClients
}

// Create creates the resource and sets the initial Terraform state.
func (r *networkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	// Retrieve values from plan
	var plan networkResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	subnetInput := make([]*SubnetInput, len(plan.Subnets))
	for i, item := range plan.Subnets {
		subnetInput[i] = &SubnetInput{
			Name:      item.Name.ValueString(),
			IpVersion: item.IPVersion.ValueString(),
			Cidr:      item.CIDR.ValueStringPointer(),
		}
	}

	// Create new network
	avZone := AvailabilityZone(plan.AvailabilityZone.ValueString())
	network, err := createNetwork(ctx, r.wxOneClients.graphqlClient, plan.Name.ValueString(), &avZone, plan.ProjectID.ValueStringPointer(), subnetInput)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error creating network",
			"Could not create network, unexpected error: "+err.Error(),
		)
		return
	}

	if network.CreateNetwork == nil || network.CreateNetwork.Msg == nil {
		err := noContentError(0, nil)
		if network.CreateNetwork != nil {
			err = noContentError(network.CreateNetwork.Code, network.CreateNetwork.Err)
		}
		resp.Diagnostics.AddError(
			"Error creating network",
			"Could not create network: "+err.Error(),
		)
		return
	}

	// Map response body to schema and populate Computed attribute values
	plan.ID = types.StringValue(network.CreateNetwork.Msg.Id)

	created := make([]subnetModel, 0, len(network.CreateNetwork.Msg.Subnets))
	for _, item := range network.CreateNetwork.Msg.Subnets {
		created = append(created, newSubnetModel(item.Id, item.Name, item.IpVersion, item.Cidr))
	}
	for i, item := range orderSubnets(plan.Subnets, created) {
		if i < len(plan.Subnets) {
			plan.Subnets[i].ID = item.ID
		}
	}

	// Set state to fully populated data
	diags = resp.State.Set(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Read refreshes the Terraform state with the latest data.
func (r *networkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	// Get current state
	var state networkResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Get refreshed network value from WX-ONE
	network, err := getNetwork(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	if err != nil {
		if isNotFoundError(err) {
			resp.State.RemoveResource(ctx)
			return
		} else {
			resp.Diagnostics.AddError(
				"Error Reading WX-ONE",
				"Could not read WX-ONE network ID "+state.ID.ValueString()+": "+err.Error(),
			)
			return
		}
	}

	if network.GetNetwork == nil || network.GetNetwork.Msg == nil {
		resp.Diagnostics.AddError(
			"Error Reading WX-ONE",
			"Could not read WX-ONE network ID "+state.ID.ValueString()+": the API returned no network",
		)
		return
	}

	msg := network.GetNetwork.Msg
	state.Name = types.StringValue(msg.Name)
	if msg.AvailabilityZone != nil {
		state.AvailabilityZone = types.StringValue(string(*msg.AvailabilityZone))
	}

	subnets := make([]subnetModel, 0, len(msg.Subnets))
	for _, item := range msg.Subnets {
		subnets = append(subnets, newSubnetModel(item.Id, item.Name, item.IpVersion, item.Cidr))
	}
	state.Subnets = orderSubnets(state.Subnets, subnets)

	// Set refreshed state
	diags = resp.State.Set(ctx, state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Update updates the resource and sets the updated Terraform state on success.
func (r *networkResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan networkResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Update existing network
	_, err := updateNetwork(ctx, r.wxOneClients.graphqlClient, plan.ID.ValueString(), plan.ProjectID.ValueStringPointer(), plan.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Updating WX-ONE Network",
			"Could not update network, unexpected error: "+err.Error(),
		)
		return
	}

	diags = resp.State.Set(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *networkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	// Retrieve values from state
	var state networkResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Delete existing network
	_, err := deleteNetwork(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Deleting WX-ONE Network",
			"Could not delete network, unexpected error: "+err.Error(),
		)
		return
	}
}

func (r *networkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByID(ctx, "id", req, resp)
}
