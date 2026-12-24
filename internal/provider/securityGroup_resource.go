// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"slices"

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
	_ resource.Resource                = &securityGroupResource{}
	_ resource.ResourceWithConfigure   = &securityGroupResource{}
	_ resource.ResourceWithImportState = &securityGroupResource{}
)

// NewsecurityGroupResource is a helper function to simplify the provider implementation.
func NewSecurityGroupResource() resource.Resource {
	return &securityGroupResource{}
}

// securityGroupResource is the resource implementation.
type securityGroupResource struct {
	wxOneClients *WxOneClients
}

// Metadata returns the resource type name.
func (r *securityGroupResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_securityGroup"
}

// Schema defines the schema for the resource.
func (r *securityGroupResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a securityGroup. The API can not return security groups, so changes made outside of Terraform are not detected.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "ID of the securityGroup in UUID format.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Description: "Name of the securityGroup.",
				Required:    true,
			},
			"description": schema.StringAttribute{
				Description: "Description of the securityGroup.",
				Optional:    true,
			},
			"project_id": schema.StringAttribute{
				Description: "Project id of the securityGroup.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"rules": schema.ListNestedAttribute{
				Required: true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						// every update gives all rules new IDs, so the known ones
						// must not be planned
						"id": schema.StringAttribute{
							Description: "ID of the rule.",
							Computed:    true,
						},
						"name": schema.StringAttribute{
							Description: "Name of the rule.",
							Required:    true,
						},
						"description": schema.StringAttribute{
							Description: "Description of the rule.",
							Required:    true,
						},
						"direction": schema.StringAttribute{
							Description: "Direciton of the rule.",
							Required:    true,
							Validators: []validator.String{
								stringvalidator.OneOf("ingress", "egress"),
							},
						},
						"ether_type": schema.StringAttribute{
							Description: "IP Version of the rule.",
							Required:    true,
							Validators: []validator.String{
								stringvalidator.OneOf("IPv4", "IPv6"),
							},
						},
						"priority": schema.Int32Attribute{
							Description: "Priority of the rule.",
							Required:    true,
						},
						"ports": schema.StringAttribute{
							Description: "Port List, either single, all, comma separated or a range 1:256 of the rule.",
							Required:    true,
						},
						"protocol": schema.StringAttribute{
							Description: "Protocol of the rule.",
							Required:    true,
						},
						"protocol_int": schema.Int32Attribute{
							Description: "Protocol Number of the rule if protocol is set to int.",
							Optional:    true,
						},
						"cidr": schema.StringAttribute{
							Description: "CIDR of the rule.",
							Required:    true,
						},
						"action": schema.StringAttribute{
							Description: "Action of the rule.",
							Required:    true,
							Validators: []validator.String{
								stringvalidator.OneOf("accept", "drop", "reject"),
							},
						},
					},
				},
			},
		},
	}
}

type securityGroupResourceModel struct {
	ID          types.String             `tfsdk:"id"`
	Name        types.String             `tfsdk:"name"`
	Description types.String             `tfsdk:"description"`
	ProjectID   types.String             `tfsdk:"project_id"`
	Rules       []securityGroupRuleModel `tfsdk:"rules"`
}

type securityGroupRuleModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Direction   types.String `tfsdk:"direction"`
	Priority    types.Int32  `tfsdk:"priority"`
	Protocol    types.String `tfsdk:"protocol"`
	ProtocolInt types.Int32  `tfsdk:"protocol_int"`
	EtherType   types.String `tfsdk:"ether_type"`
	Ports       types.String `tfsdk:"ports"`
	Cidr        types.String `tfsdk:"cidr"`
	Action      types.String `tfsdk:"action"`
}

func securityGroupRuleInput(rules []securityGroupRuleModel) []*W1SecurityGroupRuleInput {
	input := make([]*W1SecurityGroupRuleInput, len(rules))
	for i, item := range rules {
		action := SecurityGroupRuleAction(item.Action.ValueString())

		input[i] = &W1SecurityGroupRuleInput{
			Name:        item.Name.ValueString(),
			Description: item.Description.ValueString(),
			Ports:       item.Ports.ValueString(),
			Cidr:        item.Cidr.ValueString(),
			Direction:   SecurityGroupRuleDirection(item.Direction.ValueString()),
			Priority:    int(item.Priority.ValueInt32()),
			EtherType:   EtherType(item.EtherType.ValueString()),
			Protocol:    Protocol(item.Protocol.ValueString()),
			Action:      &action,
		}

		if !item.ProtocolInt.IsNull() {
			protocolInt := int(item.ProtocolInt.ValueInt32())
			input[i].ProtocolInt = &protocolInt
		}
	}
	return input
}

// savedRule is a rule in an answer of the API.
type savedRule interface {
	GetId() string
	GetName() *string
	GetDescription() *string
	GetDirection() SecurityGroupRuleDirection
	GetEtherType() EtherType
	GetPriority() int
	GetProtocol() Protocol
	GetCidr() string
	GetAction() *SecurityGroupRuleAction
}

// setRuleIDs gives the rules the IDs of the saved ones with the same content:
// the API promises no order. Ports are not compared, the API returns lists in
// another notation. Rules without a match get the IDs that are left.
func setRuleIDs(rules []securityGroupRuleModel, saved []savedRule) {
	rest := slices.Clone(saved)

	matched := make([]bool, len(rules))
	for i, rule := range rules {
		j := slices.IndexFunc(rest, func(s savedRule) bool {
			return s.GetName() != nil && *s.GetName() == rule.Name.ValueString() &&
				s.GetDescription() != nil && *s.GetDescription() == rule.Description.ValueString() &&
				string(s.GetDirection()) == rule.Direction.ValueString() &&
				string(s.GetEtherType()) == rule.EtherType.ValueString() &&
				s.GetPriority() == int(rule.Priority.ValueInt32()) &&
				string(s.GetProtocol()) == rule.Protocol.ValueString() &&
				s.GetCidr() == rule.Cidr.ValueString() &&
				s.GetAction() != nil && string(*s.GetAction()) == rule.Action.ValueString()
		})
		if j >= 0 {
			rules[i].ID = types.StringValue(rest[j].GetId())
			rest = slices.Delete(rest, j, j+1)
			matched[i] = true
		}
	}

	for i := range rules {
		if matched[i] {
			continue
		}
		rules[i].ID = types.StringNull()
		if len(rest) > 0 {
			rules[i].ID = types.StringValue(rest[0].GetId())
			rest = rest[1:]
		}
	}
}

// Configure adds the provider configured client to the resource.
func (r *securityGroupResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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
func (r *securityGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	// Retrieve values from plan
	var plan securityGroupResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	ruleInput := securityGroupRuleInput(plan.Rules)

	// Create new securityGroup
	securityGroup, err := createSecurityGroup(ctx, r.wxOneClients.graphqlClient, plan.Name.ValueString(), plan.ProjectID.ValueString(), plan.Description.ValueStringPointer(), ruleInput)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error creating securityGroup",
			"Could not create securityGroup, unexpected error: "+err.Error(),
		)
		return
	}

	if securityGroup.CreateSecurityGroup == nil || securityGroup.CreateSecurityGroup.Msg == nil {
		err := noContentError(0, nil)
		if securityGroup.CreateSecurityGroup != nil {
			err = noContentError(securityGroup.CreateSecurityGroup.Code, securityGroup.CreateSecurityGroup.Err)
		}
		resp.Diagnostics.AddError(
			"Error creating securityGroup",
			"Could not create securityGroup: "+err.Error(),
		)
		return
	}

	// Map response body to schema and populate Computed attribute values
	plan.ID = types.StringValue(securityGroup.CreateSecurityGroup.Msg.Id)

	saved := make([]savedRule, 0, len(plan.Rules))
	for _, item := range securityGroup.CreateSecurityGroup.Msg.Rules {
		saved = append(saved, item)
	}
	setRuleIDs(plan.Rules, saved)

	// Set state to fully populated data
	diags = resp.State.Set(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Read refreshes the Terraform state with the latest data.
func (r *securityGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	// Get current state
	var state securityGroupResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The API has no query for security groups, neither for one nor for the
	// ones of a project. The state stays what was applied last.
	diags = resp.State.Set(ctx, state)
	resp.Diagnostics.Append(diags...)
}

// Update updates the resource and sets the updated Terraform state on success.
func (r *securityGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan securityGroupResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	ruleInput := securityGroupRuleInput(plan.Rules)

	// Update existing securityGroup
	securityGroup, err := setSecurityGroup(ctx, r.wxOneClients.graphqlClient, plan.ID.ValueString(), plan.Name.ValueString(), plan.ProjectID.ValueString(), plan.Description.ValueStringPointer(), ruleInput)
	if isNotFoundError(err) {
		resp.Diagnostics.AddError(
			"Error Updating WX-ONE securityGroup",
			"The securityGroup ID "+plan.ID.ValueString()+" does not exist any more. "+
				"To create it again, run terraform apply with -replace and the address of this resource.",
		)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Updating WX-ONE securityGroup",
			"Could not update securityGroup, unexpected error: "+err.Error(),
		)
		return
	}
	if securityGroup.SetSecurityGroup == nil || securityGroup.SetSecurityGroup.Msg == nil {
		err := noContentError(0, nil)
		if securityGroup.SetSecurityGroup != nil {
			err = noContentError(securityGroup.SetSecurityGroup.Code, securityGroup.SetSecurityGroup.Err)
		}
		resp.Diagnostics.AddError(
			"Error Updating WX-ONE securityGroup",
			"Could not update securityGroup: "+err.Error(),
		)
		return
	}

	// an update writes all rules anew, with new IDs
	saved := make([]savedRule, 0, len(plan.Rules))
	for _, item := range securityGroup.SetSecurityGroup.Msg.Rules {
		saved = append(saved, item)
	}
	setRuleIDs(plan.Rules, saved)

	diags = resp.State.Set(ctx, plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *securityGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	// Retrieve values from state
	var state securityGroupResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Delete existing securityGroup, one that is gone already is fine
	_, err := deleteSecurityGroup(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	if err != nil && !isNotFoundError(err) {
		resp.Diagnostics.AddError(
			"Error Deleting WX-ONE securityGroup",
			"Could not delete securityGroup, unexpected error: "+err.Error(),
		)
		return
	}
}

func (r *securityGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByID(ctx, "id", req, resp)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.AddWarning(
		"Security group is imported without its content",
		"The WX-ONE API can not return security groups. Whether the group exists, its name and its rules are not checked; "+
			"the next apply replaces them with the ones of the configuration.",
	)
}
