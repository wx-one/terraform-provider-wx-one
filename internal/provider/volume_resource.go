// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &volumeResource{}
	_ resource.ResourceWithConfigure   = &volumeResource{}
	_ resource.ResourceWithImportState = &volumeResource{}
	_ resource.ResourceWithModifyPlan  = &volumeResource{}
)

// NewVolumeResource is a helper function to simplify the provider implementation.
func NewVolumeResource() resource.Resource {
	return &volumeResource{}
}

type volumeResource struct {
	clientResource
}

type volumeModel struct {
	ID         types.String `tfsdk:"id"`
	ProjectID  types.String `tfsdk:"project_id"`
	Name       types.String `tfsdk:"name"`
	Size       types.Int64  `tfsdk:"size"`
	VolumeType types.String `tfsdk:"volume_type"`
}

// Metadata returns the resource type name.
func (r *volumeResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_volume"
}

// Schema defines the schema for the resource.
func (r *volumeResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a volume.",
		MarkdownDescription: `Manages a volume.

A volume can grow, but not shrink. It can only grow once it has been attached to an instance for the first time. The file system on it has to be extended in the instance afterwards.

~> **Data loss** Another name or volume type replaces the volume, and its data is gone. Set ` + "`prevent_destroy`" + ` in the ` + "`lifecycle`" + ` of a volume that must not be lost.`,
		Attributes: map[string]schema.Attribute{
			"id": computedID("ID of the volume in UUID format."),
			"project_id": schema.StringAttribute{
				Description:   "Project id of the volume.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"name": schema.StringAttribute{
				Description:   "Name of the volume. Another name replaces it.",
				Required:      true,
				PlanModifiers: replaceString(),
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"size": schema.Int64Attribute{
				Description: "Size in GB. It can only become larger.",
				Required:    true,
				Validators:  []validator.Int64{int64validator.AtLeast(1)},
			},
			"volume_type": schema.StringAttribute{
				Description:   "ssd, nvme_ssd or super_disk. Another type replaces the volume.",
				Required:      true,
				PlanModifiers: replaceString(),
				Validators:    []validator.String{stringvalidator.OneOf("ssd", "nvme_ssd", "super_disk")},
			},
		},
	}
}

// ModifyPlan refuses to shrink a volume.
func (r *volumeResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var state, plan volumeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.Size.IsUnknown() || len(resp.RequiresReplace) > 0 {
		return
	}
	// another name, type or project makes a new volume, of any size
	if !plan.Name.Equal(state.Name) || !plan.VolumeType.Equal(state.VolumeType) || !plan.ProjectID.Equal(state.ProjectID) {
		return
	}
	if plan.Size.ValueInt64() < state.Size.ValueInt64() {
		resp.Diagnostics.AddAttributeError(path.Root("size"), "Volumes can not shrink",
			fmt.Sprintf("The volume %s has %d GB and can not get smaller, %d GB are configured. For a smaller volume create a new one and copy the data.",
				state.Name.ValueString(), state.Size.ValueInt64(), plan.Size.ValueInt64()))
	}
}

// Create creates the resource and sets the initial Terraform state.
func (r *volumeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan volumeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	answer, err := createVolume(ctx, r.wxOneClients.graphqlClient, plan.ProjectID.ValueString(), plan.Name.ValueString(),
		int(plan.Size.ValueInt64()), W1VolumeType(plan.VolumeType.ValueString()))
	if err == nil && (answer.CreateVolume == nil || answer.CreateVolume.Msg == nil) {
		err = errors.New("the API returned no volume")
		if answer.CreateVolume != nil {
			err = noContentError(answer.CreateVolume.Code, answer.CreateVolume.Err)
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Error creating volume", "Could not create the volume "+plan.Name.ValueString()+": "+err.Error())
		return
	}

	plan.ID = types.StringValue(answer.CreateVolume.Msg.Id)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *volumeResource) read(ctx context.Context, model *volumeModel) error {
	answer, err := getVolume(ctx, r.wxOneClients.graphqlClient, model.ID.ValueString(), model.ProjectID.ValueString())
	if err != nil {
		return err
	}
	if answer.GetVolume == nil || answer.GetVolume.Msg == nil {
		return errors.New("the API returned no volume")
	}
	model.Name = types.StringValue(answer.GetVolume.Msg.Name)
	model.Size = types.Int64Value(int64(answer.GetVolume.Msg.Size))
	model.VolumeType = types.StringValue(string(answer.GetVolume.Msg.VolumeType))
	return nil
}

// Read refreshes the Terraform state with the latest data.
func (r *volumeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state volumeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.read(ctx, &state)
	if isNotFoundError(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", "Could not read the volume ID "+state.ID.ValueString()+": "+err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update extends the volume and waits until it has its new size.
func (r *volumeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan volumeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	answer, err := extendVolume(ctx, r.wxOneClients.graphqlClient, plan.ID.ValueString(), plan.ProjectID.ValueString(), int(plan.Size.ValueInt64()))
	if err == nil && answer.ExtendVolume != nil {
		err = refused(nil, answer.ExtendVolume.Code, answer.ExtendVolume.Err)
	}
	if err != nil {
		reason := err.Error()
		if strings.Contains(reason, "No base instruction") {
			reason += "\n\nA volume can only grow once it has been attached to an instance for the first time."
		}
		resp.Diagnostics.AddError("Error extending volume", "Could not extend the volume "+plan.Name.ValueString()+": "+reason)
		return
	}

	done, err := volumeGrowth.repeat(ctx, func() (bool, error) {
		current := plan
		if err := r.read(ctx, &current); err != nil {
			return false, err
		}
		return current.Size.ValueInt64() >= plan.Size.ValueInt64(), nil
	})
	if err != nil {
		resp.Diagnostics.AddError("Error extending volume", "Could not read the size of the volume "+plan.Name.ValueString()+": "+err.Error())
		return
	}
	if !done {
		resp.Diagnostics.AddError("Volume not extended yet",
			fmt.Sprintf("The volume %s did not have its new size after %s. It may still get it: the next plan shows whether it has.", plan.Name.ValueString(), volumeGrowth.atMost))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *volumeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state volumeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	answer, err := deleteVolume(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	if isNotFoundError(err) {
		return
	}
	if err == nil && answer.DeleteVolume != nil {
		err = refused(nil, answer.DeleteVolume.Code, answer.DeleteVolume.Err)
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Deleting Volume", "Could not delete the volume "+state.Name.ValueString()+": "+err.Error())
	}
}

func (r *volumeResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByID(ctx, "id", req, resp)
}
