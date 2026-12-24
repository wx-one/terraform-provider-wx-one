// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const maxAllowedSources = 32

var (
	_ resource.Resource                = &instanceAllowedSourcesResource{}
	_ resource.ResourceWithConfigure   = &instanceAllowedSourcesResource{}
	_ resource.ResourceWithImportState = &instanceAllowedSourcesResource{}
)

// NewInstanceAllowedSourcesResource is a helper function to simplify the provider implementation.
func NewInstanceAllowedSourcesResource() resource.Resource {
	return &instanceAllowedSourcesResource{}
}

type instanceAllowedSourcesResource struct {
	clientResource
}

type instanceAllowedSourcesModel struct {
	ID             types.String   `tfsdk:"id"`
	ProjectID      types.String   `tfsdk:"project_id"`
	InstanceID     types.String   `tfsdk:"instance_id"`
	AllowedSources []types.String `tfsdk:"allowed_sources"`
}

// parseSource reads an address or a prefix. An address is the prefix of only
// itself.
func parseSource(source string) (netip.Prefix, error) {
	if address, err := netip.ParseAddr(source); err == nil && address.Zone() == "" {
		return netip.PrefixFrom(address, address.BitLen()), nil
	}
	prefix, err := netip.ParsePrefix(source)
	if err != nil {
		return prefix, fmt.Errorf("%q is no address and no prefix", source)
	}
	if prefix != prefix.Masked() {
		return prefix, fmt.Errorf("%q has bits set behind the prefix, %q is meant", source, prefix.Masked())
	}
	if prefix.Bits() == 0 {
		return prefix, fmt.Errorf("%q would allow every address", source)
	}
	return prefix, nil
}

// normalSources are the sources in one form and order, to compare them.
func normalSources(sources []string) []string {
	normal := make([]string, 0, len(sources))
	for _, source := range sources {
		if prefix, err := parseSource(source); err == nil {
			source = prefix.String()
		}
		normal = append(normal, source)
	}
	slices.Sort(normal)
	return slices.Compact(normal)
}

type sourceValidator struct{}

func (sourceValidator) Description(context.Context) string {
	return "must be an address or a prefix"
}

func (v sourceValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (sourceValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := parseSource(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid source", err.Error())
	}
}

// Metadata returns the resource type name.
func (r *instanceAllowedSourcesResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_instance_allowed_sources"
}

// Schema defines the schema for the resource.
func (r *instanceAllowedSourcesResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages the addresses that an instance may send from on its first interface, besides its own. " +
			"An address that moves between instances needs this, as with keepalived. " +
			"The resource manages the whole list of an instance, so there must be only one for each instance.",
		Attributes: map[string]schema.Attribute{
			"id": computedID("The same as the ID of the instance."),
			"project_id": schema.StringAttribute{
				Description:   "Project id of the instance.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"instance_id": schema.StringAttribute{
				Description:   "ID of the instance.",
				Required:      true,
				PlanModifiers: replaceString(),
			},
			"allowed_sources": schema.SetAttribute{
				Description: fmt.Sprintf("Addresses and prefixes: floating IPs of the project or of others in the organization, "+
					"and what lies in the network of the instance. At most %d.", maxAllowedSources),
				ElementType: types.StringType,
				Required:    true,
				Validators: []validator.Set{
					setvalidator.SizeBetween(1, maxAllowedSources),
					setvalidator.ValueStringsAre(sourceValidator{}),
				},
			},
		},
	}
}

func (m instanceAllowedSourcesModel) sources() []string {
	sources := make([]string, 0, len(m.AllowedSources))
	for _, source := range m.AllowedSources {
		sources = append(sources, source.ValueString())
	}
	return sources
}

// read returns the sources of the first interface.
func (r *instanceAllowedSourcesResource) read(ctx context.Context, model instanceAllowedSourcesModel) ([]string, error) {
	answer, err := getInstanceAllowedSources(ctx, r.wxOneClients.graphqlClient, model.ProjectID.ValueString(), model.InstanceID.ValueString())
	if err != nil {
		return nil, err
	}
	if answer.GetInstanceAllowedSources == nil || answer.GetInstanceAllowedSources.Msg == nil {
		return nil, errors.New("the API returned no interfaces")
	}
	var sources []string
	for _, nic := range answer.GetInstanceAllowedSources.Msg.Nics {
		// further interfaces have an ID
		if nic == nil || nic.NicId != nil {
			continue
		}
		for _, source := range nic.AllowedSources {
			if source != nil {
				sources = append(sources, source.Cidr)
			}
		}
	}
	return sources, nil
}

func (r *instanceAllowedSourcesResource) set(ctx context.Context, model instanceAllowedSourcesModel, sources []string) error {
	return r.wxOneClients.onInstance(ctx, model.InstanceID.ValueString(), func() error {
		answer, err := setInstanceAllowedSources(ctx, r.wxOneClients.graphqlClient, model.ProjectID.ValueString(), model.InstanceID.ValueString(), sources)
		if err == nil && answer.SetInstanceAllowedSources != nil {
			err = refused(nil, answer.SetInstanceAllowedSources.Code, answer.SetInstanceAllowedSources.Err)
		}
		return err
	})
}

// Create creates the resource and sets the initial Terraform state.
func (r *instanceAllowedSourcesResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan instanceAllowedSourcesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	instanceID := plan.InstanceID.ValueString()

	there, err := r.read(ctx, plan)
	if err == nil && len(there) > 0 && !slices.Equal(normalSources(there), normalSources(plan.sources())) {
		resp.Diagnostics.AddError("Error setting allowed sources",
			"The instance "+instanceID+" has allowed sources already, and setting them would overwrite those: "+strings.Join(there, ", ")+
				"\n\nTo manage them with Terraform, import them:\n\n  terraform import ADDRESS '"+instanceID+":"+plan.ProjectID.ValueString()+"'")
		return
	}
	if err == nil {
		err = r.set(ctx, plan, plan.sources())
	}
	if err != nil {
		resp.Diagnostics.AddError("Error setting allowed sources", "Could not set the allowed sources of the instance "+instanceID+": "+err.Error())
		return
	}

	plan.ID = plan.InstanceID
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Read refreshes the Terraform state with the latest data.
func (r *instanceAllowedSourcesResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state instanceAllowedSourcesModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	sources, err := r.read(ctx, state)
	if isNotFoundError(err) || err == nil && len(sources) == 0 {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", "Could not read the allowed sources of the instance ID "+state.InstanceID.ValueString()+": "+err.Error())
		return
	}

	state.ID = state.InstanceID
	// the API writes them in its own form, that is no change
	if !slices.Equal(normalSources(sources), normalSources(state.sources())) {
		state.AllowedSources = nil
		for _, source := range normalSources(sources) {
			state.AllowedSources = append(state.AllowedSources, types.StringValue(source))
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update replaces the list.
func (r *instanceAllowedSourcesResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan instanceAllowedSourcesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, plan, plan.sources()); err != nil {
		resp.Diagnostics.AddError("Error setting allowed sources", "Could not set the allowed sources of the instance "+plan.InstanceID.ValueString()+": "+err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Delete empties the list.
func (r *instanceAllowedSourcesResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state instanceAllowedSourcesModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, state, []string{}); err != nil && !isNotFoundError(err) {
		resp.Diagnostics.AddError("Error removing allowed sources", "Could not remove the allowed sources of the instance "+state.InstanceID.ValueString()+": "+err.Error())
	}
}

func (r *instanceAllowedSourcesResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importParts(ctx, "instance_id:project_id", []string{"instance_id", "project_id"}, req, resp)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("allowed_sources"), []string{})...)
	}
}
