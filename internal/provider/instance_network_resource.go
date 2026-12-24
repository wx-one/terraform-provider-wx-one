// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &instanceNetworkResource{}
	_ resource.ResourceWithConfigure   = &instanceNetworkResource{}
	_ resource.ResourceWithImportState = &instanceNetworkResource{}
)

// NewInstanceNetworkResource is a helper function to simplify the provider implementation.
func NewInstanceNetworkResource() resource.Resource {
	return &instanceNetworkResource{}
}

type instanceNetworkResource struct {
	clientResource
}

type instanceNetworkModel struct {
	ID          types.String `tfsdk:"id"`
	ProjectID   types.String `tfsdk:"project_id"`
	InstanceID  types.String `tfsdk:"instance_id"`
	NetworkID   types.String `tfsdk:"network_id"`
	VLAN        types.Int64  `tfsdk:"vlan"`
	Addresses   types.List   `tfsdk:"addresses"`
	GuestConfig types.String `tfsdk:"guest_config"`
}

// Metadata returns the resource type name.
func (r *instanceNetworkResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_instance_network"
}

// Schema defines the schema for the resource.
func (r *instanceNetworkResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Attaches a further network to an instance. It arrives as a VLAN on the first interface, " +
			"which the instance has to set up: guest_config has the configuration for it. Not every host offers this yet, the API refuses it there.",
		Attributes: map[string]schema.Attribute{
			"id": computedID("ID of the attachment in UUID format."),
			"project_id": schema.StringAttribute{
				Description:   "Project id of the instance and the network.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"instance_id": schema.StringAttribute{
				Description:   "ID of the instance.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"network_id": schema.StringAttribute{
				Description:   "ID of the network. The instance must not be in it yet.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"vlan": schema.Int64Attribute{
				Description: "ID of the VLAN on the first interface of the instance.",
				Computed:    true,
			},
			"addresses": schema.ListAttribute{
				Description: "Addresses of the instance in the network.",
				ElementType: types.StringType,
				Computed:    true,
			},
			"guest_config": schema.StringAttribute{
				Description: "Configuration that sets up the VLAN in the instance.",
				Computed:    true,
			},
		},
	}
}

var errNoSuchNetwork = errors.New("the instance is not in the network")

// read fills in what the API has about the attachment with the ID.
func (r *instanceNetworkResource) read(ctx context.Context, model *instanceNetworkModel) error {
	answer, err := getInstanceNetworks(ctx, r.wxOneClients.graphqlClient, model.ProjectID.ValueString(), model.InstanceID.ValueString())
	if err != nil {
		return err
	}
	if answer.GetInstanceNetworks == nil {
		return errors.New("the API returned no networks")
	}
	if err := refused(nil, answer.GetInstanceNetworks.Code, answer.GetInstanceNetworks.Err); err != nil {
		return err
	}
	for _, network := range answer.GetInstanceNetworks.Msg {
		if network == nil || network.Id != model.ID.ValueString() {
			continue
		}
		addresses := make([]string, 0, len(network.Addresses))
		for _, address := range network.Addresses {
			if address != nil {
				addresses = append(addresses, *address)
			}
		}
		list, diags := types.ListValueFrom(ctx, types.StringType, addresses)
		if diags.HasError() {
			return errors.New("the API returned addresses of an unknown form")
		}
		model.NetworkID = types.StringPointerValue(network.NetworkId)
		model.VLAN = int64FromPointer(network.Vlan)
		model.Addresses = list
		model.GuestConfig = types.StringPointerValue(network.GuestConfig)
		return nil
	}
	return errNoSuchNetwork
}

// Create creates the resource and sets the initial Terraform state.
func (r *instanceNetworkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan instanceNetworkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var id string
	err := r.wxOneClients.onInstance(ctx, plan.InstanceID.ValueString(), func() error {
		answer, err := attachInstanceNetwork(ctx, r.wxOneClients.graphqlClient, plan.ProjectID.ValueString(), plan.InstanceID.ValueString(), plan.NetworkID.ValueString())
		if err != nil {
			return err
		}
		result := answer.AttachInstanceNetwork
		if result == nil {
			return errors.New("the API returned no attachment")
		}
		if result.Msg == nil || result.Msg.Id == nil {
			return noContentError(result.Code, result.Err)
		}
		id = *result.Msg.Id
		return nil
	})
	if err != nil {
		resp.Diagnostics.AddError("Error attaching network",
			"Could not attach the network "+plan.NetworkID.ValueString()+" to the instance "+plan.InstanceID.ValueString()+": "+err.Error())
		return
	}

	plan.ID = types.StringValue(id)
	plan.VLAN, plan.Addresses, plan.GuestConfig = types.Int64Null(), types.ListNull(types.StringType), types.StringNull()
	// whatever happens now, the attachment is there
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
	if err := r.read(ctx, &plan); err != nil {
		resp.Diagnostics.AddWarning("Network attached, but not read", "Could not read the attachment "+id+", the next refresh fills in its VLAN and addresses: "+err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Read refreshes the Terraform state with the latest data.
func (r *instanceNetworkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state instanceNetworkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.read(ctx, &state)
	if isNotFoundError(err) || errors.Is(err, errNoSuchNetwork) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", "Could not read the networks of the instance ID "+state.InstanceID.ValueString()+": "+err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update has nothing to do, every change replaces the attachment.
func (r *instanceNetworkResource) Update(context.Context, resource.UpdateRequest, *resource.UpdateResponse) {
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *instanceNetworkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state instanceNetworkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.wxOneClients.onInstance(ctx, state.InstanceID.ValueString(), func() error {
		answer, err := detachInstanceNetwork(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
		if err == nil && answer.DetachInstanceNetwork != nil {
			err = refused(nil, answer.DetachInstanceNetwork.Code, answer.DetachInstanceNetwork.Err)
		}
		return err
	})
	if err != nil && !isNotFoundError(err) {
		resp.Diagnostics.AddError("Error detaching network",
			"Could not detach the network "+state.NetworkID.ValueString()+" from the instance "+state.InstanceID.ValueString()+": "+err.Error())
	}
}

func (r *instanceNetworkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importParts(ctx, "id:instance_id:project_id", []string{"id", "instance_id", "project_id"}, req, resp)
}
