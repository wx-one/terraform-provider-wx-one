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
	_ resource.Resource                = &floatingIPv6Resource{}
	_ resource.ResourceWithConfigure   = &floatingIPv6Resource{}
	_ resource.ResourceWithImportState = &floatingIPv6Resource{}
	_ resource.Resource                = &floatingIPv6AttachmentResource{}
	_ resource.ResourceWithConfigure   = &floatingIPv6AttachmentResource{}
	_ resource.ResourceWithImportState = &floatingIPv6AttachmentResource{}
)

// NewFloatingIPv6Resource is a helper function to simplify the provider implementation.
func NewFloatingIPv6Resource() resource.Resource {
	return &floatingIPv6Resource{}
}

type floatingIPv6Resource struct {
	clientResource
}

type floatingIPv6Model struct {
	ID        types.String `tfsdk:"id"`
	ProjectID types.String `tfsdk:"project_id"`
	IP        types.String `tfsdk:"ip"`
}

// Metadata returns the resource type name.
func (r *floatingIPv6Resource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_floating_ipv6"
}

// Schema defines the schema for the resource.
func (r *floatingIPv6Resource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an IPv6 floating IP.",
		Attributes: map[string]schema.Attribute{
			"id": computedID("ID of the floating IP in UUID format."),
			"project_id": schema.StringAttribute{
				Description:   "Project id of the floating IP.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"ip": computedID("The IPv6 address."),
		},
	}
}

// Create creates the resource and sets the initial Terraform state.
func (r *floatingIPv6Resource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan floatingIPv6Model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	answer, err := allocateFloatingIPv6(ctx, r.wxOneClients.graphqlClient, plan.ProjectID.ValueString())
	if err == nil && (answer.AllocateFloatingIPv6 == nil || answer.AllocateFloatingIPv6.Msg == nil) {
		err = errors.New("the API returned no floating IP")
		if answer.AllocateFloatingIPv6 != nil {
			err = noContentError(answer.AllocateFloatingIPv6.Code, answer.AllocateFloatingIPv6.Err)
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Error creating IPv6 floating IP", "Could not create an IPv6 floating IP: "+err.Error())
		return
	}

	plan.ID = types.StringValue(answer.AllocateFloatingIPv6.Msg.Id)
	plan.IP = types.StringValue(answer.AllocateFloatingIPv6.Msg.Ip)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Read refreshes the Terraform state with the latest data.
func (r *floatingIPv6Resource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state floatingIPv6Model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	answer, err := getFloatingIP(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	// the API answers without a floating IP when there is none
	if isNotFoundError(err) || err == nil && (answer.GetFloatingIP == nil || answer.GetFloatingIP.Msg == nil) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", "Could not read the IPv6 floating IP ID "+state.ID.ValueString()+": "+err.Error())
		return
	}
	state.IP = types.StringValue(answer.GetFloatingIP.Msg.Ip)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update has nothing to do, every change replaces the floating IP.
func (r *floatingIPv6Resource) Update(context.Context, resource.UpdateRequest, *resource.UpdateResponse) {
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *floatingIPv6Resource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state floatingIPv6Model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	answer, err := releaseFloatingIPv6(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	if err == nil && answer.ReleaseFloatingIPv6 != nil {
		err = refused(nil, answer.ReleaseFloatingIPv6.Code, answer.ReleaseFloatingIPv6.Err)
	}
	if err != nil && !isNotFoundError(err) {
		resp.Diagnostics.AddError("Error Deleting IPv6 floating IP", "Could not release "+state.IP.ValueString()+": "+err.Error())
	}
}

func (r *floatingIPv6Resource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByID(ctx, "id", req, resp)
}

// NewFloatingIPv6AttachmentResource is a helper function to simplify the provider implementation.
func NewFloatingIPv6AttachmentResource() resource.Resource {
	return &floatingIPv6AttachmentResource{}
}

type floatingIPv6AttachmentResource struct {
	clientResource
}

type floatingIPv6AttachmentModel struct {
	ID             types.String `tfsdk:"id"`
	ProjectID      types.String `tfsdk:"project_id"`
	FloatingIPv6ID types.String `tfsdk:"floating_ipv6_id"`
	InstanceID     types.String `tfsdk:"instance_id"`
}

// Metadata returns the resource type name.
func (r *floatingIPv6AttachmentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_floating_ipv6_attachment"
}

// Schema defines the schema for the resource.
func (r *floatingIPv6AttachmentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Attaches an IPv6 floating IP to an instance. The instance needs an IPv6 address, its network a subnet for IPv6.",
		Attributes: map[string]schema.Attribute{
			"id": computedID("ID of the attachment, the same as the ID of the floating IP."),
			"project_id": schema.StringAttribute{
				Description:   "Project id of the floating IP and the instance.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"floating_ipv6_id": schema.StringAttribute{
				Description:   "ID of the IPv6 floating IP.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"instance_id": schema.StringAttribute{
				Description:   "ID of the instance.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
		},
	}
}

// attachedTo is the ID of the instance that has the floating IP, empty for
// none.
func (r *floatingIPv6AttachmentResource) attachedTo(ctx context.Context, model floatingIPv6AttachmentModel) (string, error) {
	answer, err := getFloatingIPAttachment(ctx, r.wxOneClients.graphqlClient, model.FloatingIPv6ID.ValueString(), model.ProjectID.ValueString())
	if err != nil {
		return "", err
	}
	if answer.GetFloatingIPAttachment == nil || answer.GetFloatingIPAttachment.Msg == nil {
		return "", nil
	}
	attachment, ok := (*answer.GetFloatingIPAttachment.Msg).(*getFloatingIPAttachmentGetFloatingIPAttachmentFloatingIPAttachmentResponseMsgFloatingIPInstanceAttachment)
	if !ok {
		return "", nil
	}
	for _, vm := range attachment.Vms {
		if vm != nil {
			return vm.VmId, nil
		}
	}
	return "", nil
}

// Create creates the resource and sets the initial Terraform state.
func (r *floatingIPv6AttachmentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan floatingIPv6AttachmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.wxOneClients.onInstance(ctx, plan.InstanceID.ValueString(), func() error {
		answer, err := attachFloatingIPv6(ctx, r.wxOneClients.graphqlClient, plan.FloatingIPv6ID.ValueString(), plan.ProjectID.ValueString(), plan.InstanceID.ValueString())
		if err == nil && answer.AttachFloatingIPv6 != nil {
			err = refused(nil, answer.AttachFloatingIPv6.Code, answer.AttachFloatingIPv6.Err)
		}
		return err
	})
	if err != nil {
		resp.Diagnostics.AddError("Error attaching IPv6 floating IP",
			"Could not attach the IPv6 floating IP "+plan.FloatingIPv6ID.ValueString()+" to the instance "+plan.InstanceID.ValueString()+": "+err.Error())
		return
	}

	plan.ID = plan.FloatingIPv6ID
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Read refreshes the Terraform state with the latest data.
func (r *floatingIPv6AttachmentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state floatingIPv6AttachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	instanceID, err := r.attachedTo(ctx, state)
	// on another instance it is another attachment, not this one
	if isNotFoundError(err) || err == nil && (instanceID == "" || !state.InstanceID.IsNull() && state.InstanceID.ValueString() != instanceID) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", "Could not read the attachment of the IPv6 floating IP ID "+state.FloatingIPv6ID.ValueString()+": "+err.Error())
		return
	}
	state.ID = state.FloatingIPv6ID
	state.InstanceID = types.StringValue(instanceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update has nothing to do, every change replaces the attachment.
func (r *floatingIPv6AttachmentResource) Update(context.Context, resource.UpdateRequest, *resource.UpdateResponse) {
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *floatingIPv6AttachmentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state floatingIPv6AttachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// the API detaches it from whatever instance has it
	instanceID, err := r.attachedTo(ctx, state)
	if err == nil && instanceID != state.InstanceID.ValueString() {
		return
	}
	if err == nil {
		err = r.wxOneClients.onInstance(ctx, instanceID, func() error {
			answer, err := detachFloatingIPv6(ctx, r.wxOneClients.graphqlClient, state.FloatingIPv6ID.ValueString(), state.ProjectID.ValueString())
			if err == nil && answer.DetachFloatingIPv6 != nil {
				err = refused(nil, answer.DetachFloatingIPv6.Code, answer.DetachFloatingIPv6.Err)
			}
			return err
		})
	}
	if err != nil && !isNotFoundError(err) {
		resp.Diagnostics.AddError("Error detaching IPv6 floating IP", "Could not detach the IPv6 floating IP "+state.FloatingIPv6ID.ValueString()+": "+err.Error())
	}
}

func (r *floatingIPv6AttachmentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importParts(ctx, "floating_ipv6_id:project_id", []string{"floating_ipv6_id", "project_id"}, req, resp)
}
