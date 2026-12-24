// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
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
	_ resource.ResourceWithModifyPlan  = &networkResource{}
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
			"ipv6": schema.BoolAttribute{
				Description: "Whether the network has an IPv6 subnet next to the configured ones. The platform assigns its prefix, see ipv6_cidr. " +
					"It can be added to an existing network, but not removed again. A new network has none by default; without a value an existing network stays as it is.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"ipv6_inbound": schema.BoolAttribute{
				Description: "Whether IPv6 connections from outside reach the network, needs ipv6. " +
					"Off for a new network by default; without a value an existing network stays as it is.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"strict_sources": schema.BoolAttribute{
				Description: "Whether instances may send only from their own addresses to other instances of the network too. " +
					"Toward the gateway this is always checked. Leave it off if instances route inside the network, as Kubernetes nodes do. " +
					"Off for a new network by default; without a value an existing network stays as it is.",
				Optional: true,
				Computed: true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"ipv6_cidr": schema.StringAttribute{
				Description: "CIDR of the IPv6 subnet the platform assigned, null without ipv6.",
				Computed:    true,
			},
			"subnets": schema.ListNestedAttribute{
				Description: "The IPv4 subnets of the network.",
				Required:    true,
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
	IPv6             types.Bool    `tfsdk:"ipv6"`
	IPv6Inbound      types.Bool    `tfsdk:"ipv6_inbound"`
	StrictSources    types.Bool    `tfsdk:"strict_sources"`
	IPv6CIDR         types.String  `tfsdk:"ipv6_cidr"`
	Subnets          []subnetModel `tfsdk:"subnets"`
}

type subnetModel struct {
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	IPVersion types.String `tfsdk:"ip_version"`
	CIDR      types.String `tfsdk:"cidr"`
}

// networkOptions is what the API says about IPv6 and the source check.
type networkOptions struct {
	ipv6     types.Bool
	inbound  types.Bool
	strict   types.Bool
	ipv6CIDR types.String
}

func newNetworkOptions(subnets []subnetModel, inbound, strict *bool) networkOptions {
	o := networkOptions{
		ipv6:     types.BoolValue(false),
		inbound:  types.BoolValue(inbound != nil && *inbound),
		strict:   types.BoolValue(strict != nil && *strict),
		ipv6CIDR: types.StringNull(),
	}
	for _, s := range subnets {
		if s.IPVersion.ValueString() == "IPv6" {
			o.ipv6 = types.BoolValue(true)
			o.ipv6CIDR = s.CIDR
			break
		}
	}
	return o
}

// fillUnknown gives the values that the plan left open.
func (o networkOptions) fillUnknown(plan *networkResourceModel) {
	for planned, value := range map[*types.Bool]types.Bool{
		&plan.IPv6:          o.ipv6,
		&plan.IPv6Inbound:   o.inbound,
		&plan.StrictSources: o.strict,
	} {
		if planned.IsUnknown() {
			*planned = value
		}
	}
	if plan.IPv6CIDR.IsUnknown() {
		plan.IPv6CIDR = o.ipv6CIDR
	}
}

// differs says whether a value is configured and not the current one. A value
// that is not configured belongs to whoever set it, e.g. in the console.
func differs(configured, current types.Bool) bool {
	return !configured.IsNull() && !configured.IsUnknown() && !configured.Equal(current)
}

// known returns a configured value for the API, nil to leave it to the API.
func known(value types.Bool) *bool {
	if value.IsNull() || value.IsUnknown() {
		return nil
	}
	return value.ValueBoolPointer()
}

func newSubnetModel(id, name string, ipVersion *IpVersion, cidr string) subnetModel {
	version := "IPv4"
	if strings.Contains(cidr, ":") {
		version = "IPv6"
	} else if ipVersion != nil {
		version = string(*ipVersion)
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

const inboundNeedsIPv6 = "ipv6_inbound lets IPv6 connections from outside reach the network, which needs a network with IPv6. Set ipv6 = true, or remove ipv6_inbound."

// ModifyPlan refuses what the API can not do and says when the IPv6 subnet changes.
func (r *networkResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// nothing to check when the network is destroyed
	if req.Plan.Raw.IsNull() {
		return
	}

	var config, plan networkOptionsModel
	resp.Diagnostics.Append(config.read(ctx, req.Config.GetAttribute)...)
	resp.Diagnostics.Append(plan.read(ctx, req.Plan.GetAttribute)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// a network that is created anew takes nothing from the one before
	existing := !req.State.Raw.IsNull()
	if existing {
		for _, name := range []string{"availability_zone", "project_id", "subnets"} {
			replaced, diags := replacesNetwork(ctx, name, req)
			resp.Diagnostics.Append(diags...)
			existing = existing && !replaced
		}
	}

	hasIPv6 := plan.IPv6
	if !existing && config.IPv6.IsNull() {
		hasIPv6 = types.BoolValue(false)
	}
	if config.IPv6Inbound.ValueBool() && !hasIPv6.IsUnknown() && !hasIPv6.ValueBool() {
		resp.Diagnostics.AddAttributeError(path.Root("ipv6_inbound"), "Inbound IPv6 needs IPv6", inboundNeedsIPv6)
	}

	if !existing {
		return
	}

	var state networkOptionsModel
	resp.Diagnostics.Append(state.read(ctx, req.State.GetAttribute)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if state.IPv6.ValueBool() && !config.IPv6.IsNull() && !config.IPv6.IsUnknown() && !config.IPv6.ValueBool() {
		resp.Diagnostics.AddAttributeError(
			path.Root("ipv6"),
			"IPv6 can not be removed from a network",
			"The network has IPv6, and that stays until the network is deleted. Set ipv6 = true or remove the attribute. "+
				"To get a network without IPv6, create a new one.",
		)
		return
	}

	// the prefix stays as long as IPv6 is not added
	if !state.IPv6.IsNull() && plan.IPv6.Equal(state.IPv6) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("ipv6_cidr"), state.IPv6CIDR)...)
	}
}

// networkOptionsModel is the part of the model that ModifyPlan looks at. The
// whole model can not be read there, subnets may still be unknown.
type networkOptionsModel struct {
	IPv6        types.Bool
	IPv6Inbound types.Bool
	IPv6CIDR    types.String
}

func (m *networkOptionsModel) read(ctx context.Context, get func(context.Context, path.Path, any) diag.Diagnostics) diag.Diagnostics {
	diags := get(ctx, path.Root("ipv6"), &m.IPv6)
	diags.Append(get(ctx, path.Root("ipv6_inbound"), &m.IPv6Inbound)...)
	diags.Append(get(ctx, path.Root("ipv6_cidr"), &m.IPv6CIDR)...)
	return diags
}

// replacesNetwork says whether the change of an attribute replaces the network.
func replacesNetwork(ctx context.Context, name string, req resource.ModifyPlanRequest) (bool, diag.Diagnostics) {
	if name != "subnets" {
		var before, after types.String
		diags := req.State.GetAttribute(ctx, path.Root(name), &before)
		diags.Append(req.Plan.GetAttribute(ctx, path.Root(name), &after)...)
		return !after.Equal(before), diags
	}

	var before, after types.List
	diags := req.State.GetAttribute(ctx, path.Root(name), &before)
	diags.Append(req.Plan.GetAttribute(ctx, path.Root(name), &after)...)
	if diags.HasError() {
		return false, diags
	}
	if after.IsUnknown() || len(after.Elements()) != len(before.Elements()) {
		return true, diags
	}
	for i := range after.Elements() {
		b, okBefore := before.Elements()[i].(types.Object)
		a, okAfter := after.Elements()[i].(types.Object)
		if !okBefore || !okAfter || a.IsUnknown() {
			return true, diags
		}
		for _, attribute := range []string{"name", "ip_version", "cidr"} {
			if !a.Attributes()[attribute].Equal(b.Attributes()[attribute]) {
				return true, diags
			}
		}
	}
	return false, diags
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

	// values that were unknown in the plan are checked here
	if plan.IPv6Inbound.ValueBool() && !plan.IPv6.ValueBool() {
		resp.Diagnostics.AddAttributeError(path.Root("ipv6_inbound"), "Inbound IPv6 needs IPv6", inboundNeedsIPv6)
		return
	}

	// Create new network
	avZone := AvailabilityZone(plan.AvailabilityZone.ValueString())
	network, err := createNetwork(ctx, r.wxOneClients.graphqlClient, plan.Name.ValueString(), &avZone, plan.ProjectID.ValueStringPointer(), subnetInput, known(plan.IPv6), known(plan.IPv6Inbound), known(plan.StrictSources))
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
	newNetworkOptions(created, network.CreateNetwork.Msg.Ipv6Inbound, network.CreateNetwork.Msg.StrictSources).fillUnknown(&plan)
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

	options := newNetworkOptions(subnets, msg.Ipv6Inbound, msg.StrictSources)
	state.IPv6 = options.ipv6
	state.IPv6Inbound = options.inbound
	state.StrictSources = options.strict
	state.IPv6CIDR = options.ipv6CIDR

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

	var config networkResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id, projectID := plan.ID.ValueString(), plan.ProjectID.ValueString()

	fail := func(what string, err error) {
		resp.Diagnostics.AddError(
			"Error Updating WX-ONE Network",
			"Could not "+what+" of network ID "+id+", unexpected error: "+err.Error(),
		)
	}

	current, err := r.readOptions(ctx, id, projectID)
	if err != nil {
		fail("read the options", err)
		return
	}

	var state networkResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !plan.Name.Equal(state.Name) {
		if _, err := updateNetwork(ctx, r.wxOneClients.graphqlClient, id, &projectID, plan.Name.ValueString()); err != nil {
			fail("change the name", err)
			return
		}
	}

	if differs(config.StrictSources, current.strict) {
		if _, err := setNetworkStrictSources(ctx, r.wxOneClients.graphqlClient, id, projectID, config.StrictSources.ValueBool()); err != nil {
			fail("change strict_sources", err)
			return
		}
	}

	setInbound := func() bool {
		if _, err := setNetworkIPv6Inbound(ctx, r.wxOneClients.graphqlClient, id, projectID, config.IPv6Inbound.ValueBool()); err != nil {
			fail("change ipv6_inbound", err)
			return false
		}
		return true
	}

	// close the network before it gets IPv6, open it only after that
	changeInbound := differs(config.IPv6Inbound, current.inbound)
	if changeInbound && !config.IPv6Inbound.ValueBool() && !setInbound() {
		return
	}

	if differs(config.IPv6, current.ipv6) {
		if !config.IPv6.ValueBool() {
			fail("remove IPv6", errors.New("a network keeps its IPv6 until it is deleted"))
			return
		}
		if _, err := addIPv6ToNetwork(ctx, r.wxOneClients.graphqlClient, id, projectID); err != nil {
			fail("add IPv6 to the subnets", err)
			return
		}
	}

	if changeInbound && config.IPv6Inbound.ValueBool() {
		if !config.IPv6.ValueBool() && !current.ipv6.ValueBool() {
			resp.Diagnostics.AddAttributeError(path.Root("ipv6_inbound"), "Inbound IPv6 needs IPv6", inboundNeedsIPv6)
			return
		}
		if !setInbound() {
			return
		}
	}

	current, err = r.readOptions(ctx, id, projectID)
	if err != nil {
		fail("read the options", err)
		return
	}
	current.fillUnknown(&plan)

	diags = resp.State.Set(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// readOptions asks the API for the current options of a network.
func (r *networkResource) readOptions(ctx context.Context, id, projectID string) (networkOptions, error) {
	network, err := getNetwork(ctx, r.wxOneClients.graphqlClient, id, projectID)
	if err != nil {
		return networkOptions{}, err
	}
	if network.GetNetwork == nil || network.GetNetwork.Msg == nil {
		return networkOptions{}, errors.New("the API returned no network")
	}

	msg := network.GetNetwork.Msg
	subnets := make([]subnetModel, 0, len(msg.Subnets))
	for _, item := range msg.Subnets {
		subnets = append(subnets, newSubnetModel(item.Id, item.Name, item.IpVersion, item.Cidr))
	}
	return newNetworkOptions(subnets, msg.Ipv6Inbound, msg.StrictSources), nil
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
