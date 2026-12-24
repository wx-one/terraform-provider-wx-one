// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &volumeAttachmentResource{}
	_ resource.ResourceWithConfigure   = &volumeAttachmentResource{}
	_ resource.ResourceWithImportState = &volumeAttachmentResource{}
)

// NewVolumeAttachmentResource is a helper function to simplify the provider implementation.
func NewVolumeAttachmentResource() resource.Resource {
	return &volumeAttachmentResource{}
}

type volumeAttachmentResource struct {
	clientResource
}

type volumeAttachmentModel struct {
	ID         types.String `tfsdk:"id"`
	ProjectID  types.String `tfsdk:"project_id"`
	VolumeID   types.String `tfsdk:"volume_id"`
	InstanceID types.String `tfsdk:"instance_id"`
	Device     types.String `tfsdk:"device"`
}

// Metadata returns the resource type name.
func (r *volumeAttachmentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_volume_attachment"
}

// Schema defines the schema for the resource.
func (r *volumeAttachmentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Attaches a volume to an instance. A volume is attached to one instance at a time. " +
			"Unmount it in the instance before the attachment is deleted or replaced.",
		Attributes: map[string]schema.Attribute{
			"id": computedID("ID of the attachment, the same as the ID of the volume."),
			"project_id": schema.StringAttribute{
				Description:   "Project id of the volume and the instance.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"volume_id": schema.StringAttribute{
				Description:   "ID of the volume.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"instance_id": schema.StringAttribute{
				Description:   "ID of the instance.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"device": schema.StringAttribute{
				Description:   "Name of the device in the instance, as in vdb. Every volume of an instance needs its own.",
				Required:      true,
				PlanModifiers: replaceString(),
				Validators:    []validator.String{stringvalidator.RegexMatches(regexp.MustCompile(`^(vd|sd)[b-z]$`), "must be a name as vdb or sdb, the first device is the disk of the instance")},
			},
		},
	}
}

// Create creates the resource and sets the initial Terraform state.
func (r *volumeAttachmentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan volumeAttachmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	volumeID, instanceID := plan.VolumeID.ValueString(), plan.InstanceID.ValueString()

	attached, err := r.attachedTo(ctx, plan)
	if err == nil && attached != "" {
		resp.Diagnostics.AddError("Error attaching volume", "The volume "+volumeID+" is attached to the instance "+attached+" already. "+
			"Detach it there, or import the attachment:\n\n  terraform import ADDRESS '"+volumeID+":"+plan.ProjectID.ValueString()+"'")
		return
	}
	if err == nil {
		err = r.wxOneClients.onInstance(ctx, instanceID, func() error {
			answer, err := attachVolumeToInstance(ctx, r.wxOneClients.graphqlClient, volumeID, plan.ProjectID.ValueString(), instanceID, plan.Device.ValueString())
			if err == nil && answer.AttachVolumeToInstance != nil {
				err = refused(nil, answer.AttachVolumeToInstance.Code, answer.AttachVolumeToInstance.Err)
			}
			return err
		})
	}
	if err != nil {
		resp.Diagnostics.AddError("Error attaching volume", "Could not attach the volume "+volumeID+" to the instance "+instanceID+": "+err.Error())
		return
	}

	plan.ID = plan.VolumeID
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// attachedTo is the ID of the instance that has the volume, empty for none.
func (r *volumeAttachmentResource) attachedTo(ctx context.Context, model volumeAttachmentModel) (string, error) {
	answer, err := getVolumeAttachment(ctx, r.wxOneClients.graphqlClient, model.VolumeID.ValueString(), model.ProjectID.ValueString())
	if err != nil {
		return "", err
	}
	if answer.GetVolumeAttachment == nil || answer.GetVolumeAttachment.Msg == nil {
		return "", nil
	}
	return answer.GetVolumeAttachment.Msg.Id, nil
}

// Read refreshes the Terraform state with the latest data.
func (r *volumeAttachmentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state volumeAttachmentModel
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
	var volume *getVolumeResponse
	if err == nil {
		volume, err = getVolume(ctx, r.wxOneClients.graphqlClient, state.VolumeID.ValueString(), state.ProjectID.ValueString())
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", "Could not read the attachment of the volume ID "+state.VolumeID.ValueString()+": "+err.Error())
		return
	}

	state.ID = state.VolumeID
	state.InstanceID = types.StringValue(instanceID)
	if volume.GetVolume != nil && volume.GetVolume.Msg != nil && volume.GetVolume.Msg.Device != nil {
		state.Device = types.StringValue(*volume.GetVolume.Msg.Device)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update has nothing to do, every change replaces the attachment.
func (r *volumeAttachmentResource) Update(context.Context, resource.UpdateRequest, *resource.UpdateResponse) {
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *volumeAttachmentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state volumeAttachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	volumeID, instanceID := state.VolumeID.ValueString(), state.InstanceID.ValueString()

	err := r.wxOneClients.onInstance(ctx, instanceID, func() error {
		answer, err := detachVolumeFromInstance(ctx, r.wxOneClients.graphqlClient, volumeID, state.ProjectID.ValueString(), instanceID)
		if err == nil && answer.DetachVolumeFromInstance != nil {
			err = refused(nil, answer.DetachVolumeFromInstance.Code, answer.DetachVolumeFromInstance.Err)
		}
		return err
	})
	if err != nil && !isNotFoundError(err) {
		resp.Diagnostics.AddError("Error detaching volume", "Could not detach the volume "+volumeID+" from the instance "+instanceID+": "+err.Error())
	}
}

func (r *volumeAttachmentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importParts(ctx, "volume_id:project_id", []string{"volume_id", "project_id"}, req, resp)
}
