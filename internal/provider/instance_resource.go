// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure the implementation satisfies the expected interfaces.
var (
	_ resource.Resource                = &instanceResource{}
	_ resource.ResourceWithConfigure   = &instanceResource{}
	_ resource.ResourceWithImportState = &instanceResource{}
)

var SEV_TYPES = []string{"sev", "sev_es", "sev_snp", "sev_snp_vtpm"}

// NewInstanceResource is a helper function to simplify the provider implementation.
func NewInstanceResource() resource.Resource {
	return &instanceResource{}
}

// instanceResource is the resource implementation.
type instanceResource struct {
	wxOneClients *WxOneClients
}

// Metadata returns the resource type name.
func (r *instanceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_instance"
}

// Schema defines the schema for the resource.
func (r *instanceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a instance.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "ID of the instance in UUID format.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Description: "Name of the instance.",
				Required:    true,
			},
			"status": schema.StringAttribute{
				Description: "Status of the instance.",
				Computed:    true,
			},
			"wait_for_running": schema.BoolAttribute{
				Description: "If true, the resource Create() blocks until the instance leaves BUILD state. " +
					"Useful when downstream resources (securityGroupAssociation, floatingIPGroup) " +
					"depend on the VM being fully provisioned -- attaching to a still-BUILDING VM " +
					"can race the backend and return a 500. Defaults to false to preserve " +
					"existing behaviour.",
				Optional: true,
			},
			"flavor_id": schema.StringAttribute{
				Description: "Flavor of the instance.",
				Required:    true,
			},
			"subnet_id": schema.StringAttribute{
				Description: "Network subnet of the instance.",
				Required:    true,
			},
			"image_id": schema.StringAttribute{
				Description: "Image of the instance.",
				Required:    true,
			},
			"availability_zone": schema.StringAttribute{
				Description: "Availability zone of the instance.",
				Required:    true,
				Validators: []validator.String{
					stringvalidator.OneOf("wx_dus_1"),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"project_id": schema.StringAttribute{
				Description: "Project id of the instance.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"ssh_keys": schema.ListAttribute{
				Required:    true,
				Description: "Id of the subnet.",
				ElementType: types.StringType,
			},
			"additional": schema.SingleNestedAttribute{
				Optional: true,
				Attributes: map[string]schema.Attribute{
					"vtpm": schema.BoolAttribute{
						Description: "Attach a vTPM to the VM if supported",
						Optional:    true,
					},
					"uefi": schema.BoolAttribute{
						Description: "Use an UEFI Bios if supported",
						Optional:    true,
					},
					"sev_type": schema.StringAttribute{
						Description: "Select SEV Type if supported",
						Optional:    true,
						Validators: []validator.String{
							stringvalidator.OneOf(SEV_TYPES...),
						},
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.RequiresReplace(),
						},
					},
					"sev_options": schema.SingleNestedAttribute{
						Optional: true,
						Attributes: map[string]schema.Attribute{
							"dh_cert": schema.StringAttribute{
								Description: "dhcert",
								Optional:    true,
							},
							"session": schema.StringAttribute{
								Description: "session",
								Optional:    true,
							},
							"kernel_hashes": schema.StringAttribute{
								Description: "kernel hashes",
								Optional:    true,
							},
						},
					},
					"user_data": schema.SingleNestedAttribute{
						Optional: true,
						Attributes: map[string]schema.Attribute{
							"content": schema.StringAttribute{
								Description: "content",
								Required:    true,
							},
							"mode": schema.StringAttribute{
								Description: "mode",
								Optional:    true,
								Validators: []validator.String{
									stringvalidator.OneOf("deepmerge", "override"),
								},
							},
						},
					},
				},
			},
			// "floating_ips": schema.ListNestedAttribute{
			// 	Required: true,
			// 	NestedObject: schema.NestedAttributeObject{
			// 		Attributes: map[string]schema.Attribute{
			// 			"id": schema.StringAttribute{
			// 				Description: "Id of the subnet.",
			// 				Computed:    true,
			// 			},
			// 			"ip": schema.StringAttribute{
			// 				Description: "IP Version of the subnet.",
			// 				Computed:    true,
			// 			},
			// 			"nat_to_vms_private_ip": schema.BoolAttribute{
			// 				Description: "Is NAT enabled or not for this public IP.",
			// 				Computed:    true,
			// 			},
			// 		},
			// 	},
			// },
		},
	}
}

type userDataModel struct {
	Content types.String `tfsdk:"content"`
	Mode    types.String `tfsdk:"mode"`
}

type sevOptionModel struct {
	DhCert       types.String `tfsdk:"dh_cert"`
	Session      types.String `tfsdk:"session"`
	KernelHashes types.String `tfsdk:"kernel_hashes"`
}

type additionalModel struct {
	VTPM       types.Bool      `tfsdk:"vtpm"`
	Uefi       types.Bool      `tfsdk:"uefi"`
	SevType    types.String    `tfsdk:"sev_type"`
	SevOptions *sevOptionModel `tfsdk:"sev_options"`
	UserData   *userDataModel  `tfsdk:"user_data"`
}

type instanceResourceModel struct {
	ID               types.String `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	AvailabilityZone types.String `tfsdk:"availability_zone"`
	FlavorID         types.String `tfsdk:"flavor_id"`
	NetworkID        types.String `tfsdk:"subnet_id"`
	ImageID          types.String `tfsdk:"image_id"`
	Status           types.String `tfsdk:"status"`
	ProjectID        types.String `tfsdk:"project_id"`
	WaitForRunning   types.Bool   `tfsdk:"wait_for_running"`
	// FloatingIPs      []floatingIPModel `tfsdk:"floating_ips"`
	SSHKeys    []types.String   `tfsdk:"ssh_keys"`
	Additional *additionalModel `tfsdk:"additional"`
}

// type floatingIPModel struct {
// 	ID  types.String `tfsdk:"id"`
// 	IP  types.String `tfsdk:"ip"`
// 	Nat types.String `tfsdk:"nat_to_vms_private_ip"`
// }

// Configure adds the provider configured client to the resource.
func (r *instanceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// additionalInput is the API input of the additional block. What is not set in
// the configuration is left out of the request: the API refuses an empty
// sevType, it is no value of its enum.
func additionalInput(m *additionalModel) *InstanceAdditionalInput {
	if m == nil {
		return nil
	}

	additional := &InstanceAdditionalInput{
		VTPM: m.VTPM.ValueBoolPointer(),
		Uefi: m.Uefi.ValueBoolPointer(),
	}

	if v := m.SevType.ValueString(); v != "" {
		sevType := W1SevType(v)
		additional.SevType = &sevType
	}

	if m.SevOptions != nil {
		additional.SevOptions = &SevOptionsInput{
			DhCert:       m.SevOptions.DhCert.ValueStringPointer(),
			Session:      m.SevOptions.Session.ValueStringPointer(),
			KernelHashes: m.SevOptions.KernelHashes.ValueStringPointer(),
		}
	}

	if m.UserData != nil {
		additional.UserData = &UserDataInput{
			Content: json.RawMessage([]byte(m.UserData.Content.ValueString())),
		}

		if v := m.UserData.Mode.ValueString(); v != "" {
			mode := W1UserDataMode(v)
			additional.UserData.Mode = &mode
		}
	}

	return additional
}

// Create creates the resource and sets the initial Terraform state.
func (r *instanceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	// Retrieve values from plan
	var plan instanceResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	sshKeysInput := make([]string, len(plan.SSHKeys))
	for i, item := range plan.SSHKeys {
		sshKeysInput[i] = item.ValueString()
	}

	additional := additionalInput(plan.Additional)

	// Create new instance
	instance, err := createInstance(ctx, r.wxOneClients.graphqlClient, plan.NetworkID.ValueString(), plan.FlavorID.ValueString(), plan.ImageID.ValueString(), plan.ProjectID.ValueString(), plan.Name.ValueString(), sshKeysInput, AvailabilityZone(plan.AvailabilityZone.ValueString()), false, additional)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error creating instance",
			"Could not create instance, unexpected error: "+err.Error(),
		)
		return
	}

	// Map response body to schema and populate Computed attribute values
	plan.ID = types.StringValue(instance.CreateInstance.Msg.Id)
	plan.Status = types.StringValue(string(instance.CreateInstance.Msg.Status))

	// Optional: wait for the VM to leave BUILD before returning. The
	// createInstance mutation returns BUILD immediately and follow-on
	// resources (securityGroupAssociation, floatingIPGroup attach) can
	// race a still-building VM and 500. Off by default to preserve
	// existing behaviour; set `wait_for_running = true` on the resource
	// to opt in. 15 min cap covers slow-but-not-wedged hypervisor placements.
	if !plan.WaitForRunning.IsNull() && plan.WaitForRunning.ValueBool() {
		finalStatus := plan.Status.ValueString()
		if finalStatus == string(InstanceStatusBuild) {
			deadline := time.Now().Add(15 * time.Minute)
			for time.Now().Before(deadline) {
				time.Sleep(5 * time.Second)
				latest, err := getInstance(ctx, r.wxOneClients.graphqlClient, plan.ID.ValueString(), plan.ProjectID.ValueString())
				if err != nil {
					continue // transient API errors retry
				}
				s := string(latest.GetInstance.Msg.Status)
				if s != string(InstanceStatusBuild) {
					finalStatus = s
					break
				}
			}
			if finalStatus == string(InstanceStatusBuild) {
				resp.Diagnostics.AddError(
					"Instance stuck in BUILD",
					fmt.Sprintf("Instance %s did not leave BUILD within 15m; the backend has likely failed to place this VM.", plan.ID.ValueString()),
				)
				return
			}
			plan.Status = types.StringValue(finalStatus)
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
func (r *instanceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	// Get current state
	var state instanceResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Get refreshed instance value from WX-ONE
	instance, err := getInstance(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	if err != nil {
		if isNotFoundError(err) {
			resp.State.RemoveResource(ctx)
			return
		} else {
			resp.Diagnostics.AddError(
				"Error Reading WX-ONE",
				"Could not read WX-ONE instance ID "+state.ID.ValueString()+": "+err.Error(),
			)
			return
		}
	}

	if instance.GetInstance == nil || instance.GetInstance.Msg == nil {
		resp.Diagnostics.AddError(
			"Error Reading WX-ONE",
			"Could not read WX-ONE instance ID "+state.ID.ValueString()+": the API returned no instance",
		)
		return
	}

	msg := instance.GetInstance.Msg
	state.Name = types.StringValue(msg.Name)
	if msg.AvailabilityZone != nil {
		state.AvailabilityZone = types.StringValue(string(*msg.AvailabilityZone))
	}
	state.Status = types.StringValue(string(msg.Status))

	if err := fillImportedInstance(&state, msg.FlavorId, msg.Properties); err != nil {
		resp.Diagnostics.AddError(
			"Error Reading WX-ONE",
			"Could not read the properties of WX-ONE instance ID "+state.ID.ValueString()+": "+err.Error(),
		)
		return
	}

	// Set refreshed state
	diags = resp.State.Set(ctx, state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Update updates the resource and sets the updated Terraform state on success.
func (r *instanceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError(
		"Error Updating WX-ONE Instance",
		"An instance can not be updated",
	)
	return

	// var plan instanceResourceModel
	// diags := req.Plan.Get(ctx, &plan)
	// resp.Diagnostics.Append(diags...)
	// if resp.Diagnostics.HasError() {
	// 	return
	// }

	// // Update existing instance
	// _, err := updateInstance(ctx, r.wxOneClients.graphqlClient, plan.ID.ValueString(), plan.ProjectID.ValueString(), plan.Name.ValueString())
	// if err != nil {
	// 	resp.Diagnostics.AddError(
	// 		"Error Updating WX-ONE Instance",
	// 		"Could not update instance, unexpected error: "+err.Error(),
	// 	)
	// 	return
	// }

	// diags = resp.State.Set(ctx, plan)
	// resp.Diagnostics.Append(diags...)
	// if resp.Diagnostics.HasError() {
	// 	return
	// }
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *instanceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	// Retrieve values from state
	var state instanceResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Delete existing instance, one that is gone already is fine
	_, err := deleteInstance(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	if isNotFoundError(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Deleting WX-ONE Instance",
			"Could not delete instance, unexpected error: "+err.Error(),
		)
		return
	}

	err = waitForDeletion(ctx, instanceDeletion, func(ctx context.Context) error {
		_, err := getInstance(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
		return err
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Deleting WX-ONE Instance",
			"The deletion of instance ID "+state.ID.ValueString()+" was started, but it could not be confirmed: "+err.Error(),
		)
		return
	}
}

// deletionWait says how long and how often to look whether something is gone.
type deletionWait struct {
	interval time.Duration
	timeout  time.Duration
	// maxErrors is the number of failed requests in a row that ends the wait.
	maxErrors int
}

var instanceDeletion = deletionWait{interval: 6 * time.Second, timeout: 10 * time.Minute, maxErrors: 5}

// waitForDeletion asks with get until it reports that the object is not found.
func waitForDeletion(ctx context.Context, wait deletionWait, get func(context.Context) error) error {
	timeoutCtx, cancel := context.WithTimeout(ctx, wait.timeout)
	defer cancel()

	var lastErr error
	failed := 0

	for {
		err := get(timeoutCtx)

		switch {
		case isNotFoundError(err):
			return nil
		case timeoutCtx.Err() != nil:
			// the end of the wait itself, handled below
		case err != nil:
			lastErr = err
			failed++
			tflog.Warn(ctx, "Could not check the deletion", map[string]any{"error": err.Error(), "attempt": failed})
			if failed >= wait.maxErrors {
				return fmt.Errorf("%d requests in a row failed, the last one with: %w", failed, err)
			}
		default:
			lastErr = nil
			failed = 0
			tflog.Info(ctx, "Waiting for the deletion...")
		}

		select {
		case <-timeoutCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if lastErr != nil {
				return fmt.Errorf("still not deleted after %s, the last request failed with: %w", wait.timeout, lastErr)
			}
			return fmt.Errorf("still not deleted after %s", wait.timeout)
		case <-time.After(wait.interval):
		}
	}
}

// fillImportedInstance fills what an import leaves empty. Values that are in
// the state already stay as they are: an instance can not be updated, so a
// difference could not be applied.
func fillImportedInstance(state *instanceResourceModel, flavorID *string, raw *json.RawMessage) error {
	if state.FlavorID.IsNull() {
		state.FlavorID = types.StringPointerValue(flavorID)
	}

	if raw == nil || !state.NetworkID.IsNull() && !state.ImageID.IsNull() && state.SSHKeys != nil {
		return nil
	}

	var properties struct {
		NetworkID *string `json:"networkId"`
		Image     *struct {
			ID *string `json:"id"`
		} `json:"image"`
		SSHKeys []struct {
			ID string `json:"id"`
		} `json:"sshKeys"`
	}
	if err := json.Unmarshal(*raw, &properties); err != nil {
		return err
	}

	if state.NetworkID.IsNull() {
		state.NetworkID = types.StringPointerValue(properties.NetworkID)
	}
	if state.ImageID.IsNull() && properties.Image != nil {
		state.ImageID = types.StringPointerValue(properties.Image.ID)
	}
	if state.SSHKeys == nil {
		state.SSHKeys = []types.String{}
		for _, key := range properties.SSHKeys {
			state.SSHKeys = append(state.SSHKeys, types.StringValue(key.ID))
		}
	}

	return nil
}

func (r *instanceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByID(ctx, "id", req, resp)
}
