// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &dnsZoneResource{}
	_ resource.ResourceWithConfigure   = &dnsZoneResource{}
	_ resource.ResourceWithImportState = &dnsZoneResource{}
)

// NewDNSZoneResource is a helper function to simplify the provider implementation.
func NewDNSZoneResource() resource.Resource {
	return &dnsZoneResource{}
}

type dnsZoneResource struct {
	clientResource
}

type dnsZoneModel struct {
	ID          types.String `tfsdk:"id"`
	ProjectID   types.String `tfsdk:"project_id"`
	Domain      types.String `tfsdk:"domain"`
	DNSSEC      types.Bool   `tfsdk:"dnssec"`
	Nameservers types.List   `tfsdk:"nameservers"`
	Status      types.String `tfsdk:"status"`
	DSRecords   types.List   `tfsdk:"ds_records"`
}

// Metadata returns the resource type name.
func (r *dnsZoneResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_zone"
}

var domainPattern = regexp.MustCompile(`^([a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Schema defines the schema for the resource.
func (r *dnsZoneResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a DNS zone. The zone answers once the domain is delegated to its nameservers at the registrar. " +
			"Destroying the zone deletes all its records, also those that Terraform does not manage, " +
			"and a zone that is created again gets other nameservers.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "ID of the zone in UUID format.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				Description:   "Project id of the zone.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"domain": schema.StringAttribute{
				Description:   "Domain of the zone, e.g. example.com. In lower case, without a dot at the end; an internationalized domain in its xn-- form.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					stringvalidator.LengthAtMost(253),
					stringvalidator.RegexMatches(domainPattern, "must be a domain in lower case without a dot at the end, e.g. example.com"),
				},
			},
			"dnssec": schema.BoolAttribute{
				Description: "Whether the zone is signed with DNSSEC, false by default. " +
					"It can be turned on once the zone is active: until then an apply warns, and a later one turns it on. " +
					"Enter ds_records at the registrar after that. Before it is turned off, the DS records have to be removed there.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
			},
			"nameservers": schema.ListAttribute{
				Description:   "Nameservers of the zone. Enter them for the domain at its registrar.",
				ElementType:   types.StringType,
				Computed:      true,
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
			},
			"status": schema.StringAttribute{
				Description: "Status of the zone: pending until the domain is delegated to the nameservers, then active.",
				Computed:    true,
			},
			"ds_records": schema.ListAttribute{
				Description: "DS records of the zone for the registrar, empty without DNSSEC.",
				ElementType: types.StringType,
				Computed:    true,
			},
		},
	}
}

// zoneAnswer is what the API returns about a zone.
type zoneAnswer struct {
	ID         *string
	Domain     *string
	NS1, NS2   *string
	Status     *string
	DNSSEC     *bool
	DNSSECData *json.RawMessage
}

func (m *dnsZoneModel) fill(ctx context.Context, z zoneAnswer) diag.Diagnostics {
	m.ID = types.StringPointerValue(z.ID)
	m.Domain = types.StringPointerValue(z.Domain)
	m.Status = types.StringPointerValue(z.Status)
	m.DNSSEC = types.BoolValue(z.DNSSEC != nil && *z.DNSSEC)

	nameservers := []string{}
	for _, ns := range []*string{z.NS1, z.NS2} {
		if ns != nil {
			nameservers = append(nameservers, *ns)
		}
	}
	var diags, d diag.Diagnostics
	m.Nameservers, diags = types.ListValueFrom(ctx, types.StringType, nameservers)

	records := []string{}
	if m.DNSSEC.ValueBool() {
		records = dsRecords(z.DNSSECData)
	}
	m.DSRecords, d = types.ListValueFrom(ctx, types.StringType, records)
	diags.Append(d...)
	return diags
}

// dsRecords reads the DS records out of the keys of a zone.
func dsRecords(data *json.RawMessage) []string {
	records := []string{}
	if data == nil {
		return records
	}
	var keys []struct {
		Active *bool    `json:"active"`
		DS     []string `json:"ds"`
	}
	if err := json.Unmarshal(*data, &keys); err != nil {
		return records
	}
	for _, key := range keys {
		if key.Active == nil || *key.Active {
			records = append(records, key.DS...)
		}
	}
	return records
}

func (r *dnsZoneResource) read(ctx context.Context, id, projectID string) (zoneAnswer, error) {
	answer, err := getDomainZone(ctx, r.wxOneClients.graphqlClient, id, projectID)
	if err != nil {
		return zoneAnswer{}, err
	}
	if answer.GetDomainZone == nil || answer.GetDomainZone.Msg == nil {
		return zoneAnswer{}, errors.New("the API returned no zone")
	}
	z := answer.GetDomainZone.Msg
	return zoneAnswer{ID: z.Id, Domain: z.Domain, NS1: z.Ns1, NS2: z.Ns2, Status: z.Status, DNSSEC: z.DnssecEnabled, DNSSECData: z.DnssecData}, nil
}

// Create creates the resource and sets the initial Terraform state.
func (r *dnsZoneResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan dnsZoneModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	answer, err := createDomainZone(ctx, r.wxOneClients.graphqlClient, plan.ProjectID.ValueString(), plan.Domain.ValueString())
	if err == nil && (answer.CreateDomainZone == nil || answer.CreateDomainZone.Msg == nil) {
		err = errors.New("the API returned no zone")
		if answer.CreateDomainZone != nil {
			err = noContentError(answer.CreateDomainZone.Code, answer.CreateDomainZone.Err)
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Error creating DNS zone", "Could not create the zone "+plan.Domain.ValueString()+": "+err.Error())
		return
	}

	z := answer.CreateDomainZone.Msg
	wanted := plan.DNSSEC
	created := zoneAnswer{ID: z.Id, Domain: z.Domain, NS1: z.Ns1, NS2: z.Ns2, Status: z.Status, DNSSEC: z.DnssecEnabled, DNSSECData: z.DnssecData}
	resp.Diagnostics.Append(plan.fill(ctx, created)...)

	// the zone is in the state, whatever happens to DNSSEC
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
	if resp.Diagnostics.HasError() || wanted.Equal(plan.DNSSEC) {
		return
	}

	plan.DNSSEC = wanted
	r.setDNSSEC(ctx, &plan, created, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// setDNSSEC brings DNSSEC of the zone to the planned value. A zone that is
// not active yet can not be signed. That is a warning and no error: an error
// would mark a new zone for replacement, which gives it other nameservers,
// and it would hold back the records of the zone.
func (r *dnsZoneResource) setDNSSEC(ctx context.Context, plan *dnsZoneModel, current zoneAnswer, diags *diag.Diagnostics) {
	id, projectID, domain := plan.ID.ValueString(), plan.ProjectID.ValueString(), plan.Domain.ValueString()

	if plan.DNSSEC.ValueBool() {
		if current.Status == nil || *current.Status != "active" {
			diags.AddAttributeWarning(
				path.Root("dnssec"),
				"DNSSEC is not turned on yet",
				"The zone "+domain+" is not active yet, and only an active zone can be signed. "+
					"Enter its nameservers at the registrar of the domain. "+
					"Once the status of the zone is active, the next apply turns DNSSEC on.",
			)
			return
		}
		answer, err := enableDnssecForDomainZone(ctx, r.wxOneClients.graphqlClient, projectID, id)
		if err == nil && answer.EnableDnssecForDomainZone != nil {
			err = refused(nil, answer.EnableDnssecForDomainZone.Code, answer.EnableDnssecForDomainZone.Err)
		}
		if err != nil {
			diags.AddAttributeError(path.Root("dnssec"), "Error turning DNSSEC on", "Could not turn on DNSSEC for "+domain+": "+err.Error())
			return
		}
	} else {
		answer, err := disableDnssecForDomainZone(ctx, r.wxOneClients.graphqlClient, projectID, id)
		if err == nil && answer.DisableDnssecForDomainZone != nil {
			err = refused(nil, answer.DisableDnssecForDomainZone.Code, answer.DisableDnssecForDomainZone.Err)
		}
		if err != nil {
			diags.AddAttributeError(path.Root("dnssec"), "Error turning DNSSEC off", "Could not turn off DNSSEC for "+domain+": "+err.Error())
			return
		}
	}

	z, err := r.read(ctx, id, projectID)
	if err != nil {
		diags.AddError("Error Reading WX-ONE", "Could not read the DNS zone "+domain+": "+err.Error())
		return
	}
	diags.Append(plan.fill(ctx, z)...)
}

// Read refreshes the Terraform state with the latest data.
func (r *dnsZoneResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state dnsZoneModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	z, err := r.read(ctx, state.ID.ValueString(), state.ProjectID.ValueString())
	if isNotFoundError(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", "Could not read the DNS zone ID "+state.ID.ValueString()+": "+err.Error())
		return
	}

	resp.Diagnostics.Append(state.fill(ctx, z)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update turns DNSSEC on or off, everything else replaces the zone.
func (r *dnsZoneResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan dnsZoneModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	current, err := r.read(ctx, plan.ID.ValueString(), plan.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Error Updating DNS Zone", "Could not read the DNS zone ID "+plan.ID.ValueString()+": "+err.Error())
		return
	}

	wanted := plan.DNSSEC
	resp.Diagnostics.Append(plan.fill(ctx, current)...)
	if !wanted.Equal(plan.DNSSEC) {
		plan.DNSSEC = wanted
		r.setDNSSEC(ctx, &plan, current, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *dnsZoneResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state dnsZoneModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	answer, err := deleteDomainZone(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	if isNotFoundError(err) {
		return
	}
	if err == nil && answer.DeleteDomainZone != nil {
		err = refused(nil, answer.DeleteDomainZone.Code, answer.DeleteDomainZone.Err)
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Deleting DNS Zone", "Could not delete the zone "+state.Domain.ValueString()+": "+err.Error())
	}
}

func (r *dnsZoneResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByID(ctx, "id", req, resp)
}
