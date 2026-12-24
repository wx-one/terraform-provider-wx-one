// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                   = &dnsRecordResource{}
	_ resource.ResourceWithConfigure      = &dnsRecordResource{}
	_ resource.ResourceWithImportState    = &dnsRecordResource{}
	_ resource.ResourceWithValidateConfig = &dnsRecordResource{}
)

// NewDNSRecordResource is a helper function to simplify the provider implementation.
func NewDNSRecordResource() resource.Resource {
	return &dnsRecordResource{}
}

type dnsRecordResource struct {
	clientResource
}

type dnsRecordModel struct {
	ID        types.String `tfsdk:"id"`
	ProjectID types.String `tfsdk:"project_id"`
	ZoneID    types.String `tfsdk:"zone_id"`
	Name      types.String `tfsdk:"name"`
	FQDN      types.String `tfsdk:"fqdn"`
	Type      types.String `tfsdk:"type"`
	TTL       types.Int64  `tfsdk:"ttl"`
	Records   types.Set    `tfsdk:"records"`
}

// Metadata returns the resource type name.
func (r *dnsRecordResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_record"
}

// Schema defines the schema for the resource.
func (r *dnsRecordResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}

	resp.Schema = schema.Schema{
		Description: "Manages all records of one name and type in a DNS zone. " +
			"Records that exist already are not taken over, import them instead.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "ID in the form zone_id:fqdn:type.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				Description:   "Project id of the zone.",
				Required:      true,
				PlanModifiers: replace,
			},
			"zone_id": schema.StringAttribute{
				Description:   "ID of the zone.",
				Required:      true,
				PlanModifiers: replace,
			},
			"name": schema.StringAttribute{
				Description: "Name of the record in full, e.g. www.example.com. A name that does not end with the domain of the zone is relative to it, " +
					"so www means the same; @ is the domain itself. A wildcard has the form *.example.com.",
				Required: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIf(otherRecordName, "Another name replaces the record.", "Another name replaces the record."),
				},
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 254),
					stringvalidator.RegexMatches(regexp.MustCompile(`^(@|(\*\.)?([A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?\.)*[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?\.?|\*)$`),
						"must be a DNS name, e.g. www.example.com"),
				},
			},
			"fqdn": schema.StringAttribute{
				Description:   "Full name of the record in lower case.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"type": schema.StringAttribute{
				Description:   "Type of the record: " + strings.Join(dnsRecordTypes, ", ") + ".",
				Required:      true,
				PlanModifiers: replace,
				Validators:    []validator.String{stringvalidator.OneOf(dnsRecordTypes...)},
			},
			"ttl": schema.Int64Attribute{
				Description: "How long resolvers may keep the record, in seconds from 30 to 86400. 300 by default.",
				Optional:    true,
				Computed:    true,
				Default:     int64default.StaticInt64(300),
				Validators:  []validator.Int64{int64validator.Between(30, 86400)},
			},
			"records": schema.SetAttribute{
				Description: "Values of the record, in no particular order. The priority of MX and SRV is part of the value: 10 mail.example.com. " +
					"Names in a value are full names, with or without the dot at the end. A text needs no quotes and may be longer than 255 characters.",
				ElementType: types.StringType,
				Required:    true,
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
				},
			},
		},
	}
}

// otherRecordName asks for a replacement unless the new name is only another
// form of the same one.
func otherRecordName(ctx context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
	var fqdn types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("fqdn"), &fqdn)...)
	name := strings.TrimSuffix(strings.ToLower(req.PlanValue.ValueString()), ".")
	before := strings.TrimSuffix(strings.ToLower(req.StateValue.ValueString()), ".")
	resp.RequiresReplace = name != before && name != fqdn.ValueString()
}

// ValidateConfig checks the values that are known already.
func (r *dnsRecordResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config dnsRecordModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() || config.Type.IsUnknown() || config.Records.IsUnknown() {
		return
	}

	recordType := config.Type.ValueString()
	seen := map[string]bool{}
	for _, element := range config.Records.Elements() {
		value, ok := element.(types.String)
		if !ok || value.IsUnknown() || value.IsNull() {
			continue
		}
		if _, err := apiRecord(recordType, value.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("records"), "Invalid record", err.Error())
			continue
		}
		key := recordKey(recordType, value.ValueString())
		if seen[key] {
			resp.Diagnostics.AddAttributeError(path.Root("records"), "Record given twice", fmt.Sprintf("%q is the same as another value of the record.", value.ValueString()))
		}
		seen[key] = true
	}
	if recordType == "CNAME" && len(config.Records.Elements()) > 1 {
		resp.Diagnostics.AddAttributeError(path.Root("records"), "Invalid record", "A CNAME has exactly one value.")
	}
}

// zoneRRset is a name and type of the API with its values.
type zoneRRset struct {
	fqdn       string
	recordType string
	ttl        int64
	records    []string
}

// readZone returns the domain of a zone and its records.
func (r *dnsRecordResource) readZone(ctx context.Context, m dnsRecordModel) (string, []zoneRRset, error) {
	zone, err := getDomainZone(ctx, r.wxOneClients.graphqlClient, m.ZoneID.ValueString(), m.ProjectID.ValueString())
	if err != nil {
		return "", nil, err
	}
	if zone.GetDomainZone == nil || zone.GetDomainZone.Msg == nil || zone.GetDomainZone.Msg.Domain == nil {
		return "", nil, errors.New("the API returned no zone")
	}
	domain := *zone.GetDomainZone.Msg.Domain

	answer, err := getDomainZoneRecords(ctx, r.wxOneClients.graphqlClient, m.ProjectID.ValueString(), m.ZoneID.ValueString())
	if err != nil {
		return "", nil, err
	}
	if answer.GetDomainZoneRecords == nil {
		return "", nil, errors.New("the API returned no records")
	}
	if err := refused(nil, answer.GetDomainZoneRecords.Code, answer.GetDomainZoneRecords.Err); err != nil {
		return "", nil, err
	}

	var sets []zoneRRset
	for _, item := range answer.GetDomainZoneRecords.Msg {
		if item == nil || item.Name == nil || item.Type == nil {
			continue
		}
		set := zoneRRset{fqdn: apiFQDN(*item.Name, domain), recordType: *item.Type, ttl: 300}
		if item.Ttl != nil {
			set.ttl = int64(*item.Ttl)
		}
		for _, value := range item.Records {
			if value != nil {
				set.records = append(set.records, *value)
			}
		}
		sets = append(sets, set)
	}
	return domain, sets, nil
}

// isWildcardFiller says whether the platform made a record to let a wildcard
// answer beside other names. It gives way to a record of the same name.
func isWildcardFiller(set zoneRRset, sets []zoneRRset) bool {
	_, parent, ok := strings.Cut(set.fqdn, ".")
	return ok && set.recordType == "CNAME" && len(set.records) == 1 && set.records[0] == parent &&
		slices.ContainsFunc(sets, func(s zoneRRset) bool { return s.fqdn == "*."+parent })
}

// conflict says why the records can not be created, "" if they can.
func (m dnsRecordModel) conflict(domain string, sets []zoneRRset) string {
	fqdn, recordType := m.FQDN.ValueString(), m.Type.ValueString()

	if fqdn == domain && recordType == "NS" {
		return "The platform manages the nameservers of the zone itself, see the nameservers of wxone_dns_zone."
	}
	if fqdn == domain && recordType == "CNAME" {
		return "The domain of the zone itself can not be a CNAME, use A or AAAA."
	}

	for _, set := range sets {
		if set.fqdn != fqdn || isWildcardFiller(set, sets) {
			continue
		}
		if set.recordType == recordType {
			return fmt.Sprintf("There are records of the type %s for %s already, and creating them would overwrite those: %s\n\n"+
				"To manage them with Terraform, import them:\n  terraform import ADDRESS '%s:%s:%s:%s'",
				recordType, fqdn, strings.Join(set.records, ", "), m.ZoneID.ValueString(), fqdn, recordType, m.ProjectID.ValueString())
		}
		if set.recordType == "CNAME" || recordType == "CNAME" {
			return fmt.Sprintf("A CNAME can not stand beside other records of the same name, and %s has records of the type %s.", fqdn, set.recordType)
		}
	}
	return ""
}

// write replaces all values of the name and type.
func (r *dnsRecordResource) write(ctx context.Context, m dnsRecordModel, domain string) error {
	var values, records []string
	if diags := m.Records.ElementsAs(ctx, &values, false); diags.HasError() {
		return errors.New("the records could not be read from the plan")
	}
	for _, value := range values {
		record, err := apiRecord(m.Type.ValueString(), value)
		if err != nil {
			return err
		}
		records = append(records, record)
	}
	slices.Sort(records)
	if len(slices.Compact(slices.Clone(records))) != len(records) {
		return errors.New("a value is given twice")
	}

	ttl := int(m.TTL.ValueInt64())
	answer, err := upsertDomainZoneRRset(ctx, r.wxOneClients.graphqlClient, m.ProjectID.ValueString(), m.ZoneID.ValueString(),
		relativeName(m.FQDN.ValueString(), domain), DnsRecordType(m.Type.ValueString()), &ttl, records)
	if err == nil && answer.UpsertDomainZoneRRset != nil {
		err = refused(nil, answer.UpsertDomainZoneRRset.Code, answer.UpsertDomainZoneRRset.Err)
	}
	return err
}

// Create creates the resource and sets the initial Terraform state.
func (r *dnsRecordResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan dnsRecordModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	fail := func(message string) {
		resp.Diagnostics.AddError("Error creating DNS record", "Could not create "+plan.Type.ValueString()+" "+plan.Name.ValueString()+": "+message)
	}

	defer r.wxOneClients.locks.lock(plan.ZoneID.ValueString())()

	domain, sets, err := r.readZone(ctx, plan)
	if err != nil {
		fail(err.Error())
		return
	}
	fqdn, err := recordFQDN(plan.Name.ValueString(), domain)
	if err != nil {
		fail(err.Error())
		return
	}
	plan.FQDN = types.StringValue(fqdn)
	plan.ID = types.StringValue(plan.ZoneID.ValueString() + ":" + fqdn + ":" + plan.Type.ValueString())

	if reason := plan.conflict(domain, sets); reason != "" {
		fail(reason)
		return
	}
	if err := r.write(ctx, plan, domain); err != nil {
		fail(err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Read refreshes the Terraform state with the latest data.
func (r *dnsRecordResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state dnsRecordModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	domain, sets, err := r.readZone(ctx, state)
	if isNotFoundError(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", "Could not read the DNS record "+state.Name.ValueString()+": "+err.Error())
		return
	}

	fqdn, err := recordFQDN(state.Name.ValueString(), domain)
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", err.Error())
		return
	}
	recordType := state.Type.ValueString()
	i := slices.IndexFunc(sets, func(s zoneRRset) bool { return s.fqdn == fqdn && s.recordType == recordType })
	if i < 0 || isWildcardFiller(sets[i], sets) {
		resp.State.RemoveResource(ctx)
		return
	}

	state.FQDN = types.StringValue(fqdn)
	state.ID = types.StringValue(state.ZoneID.ValueString() + ":" + fqdn + ":" + recordType)
	state.TTL = types.Int64Value(sets[i].ttl)

	// values that mean the same stay as they are written in the configuration
	var known []string
	if !state.Records.IsNull() {
		resp.Diagnostics.Append(state.Records.ElementsAs(ctx, &known, false)...)
	}
	if !slices.Equal(recordKeys(recordType, known), recordKeys(recordType, sets[i].records)) {
		records, diags := types.SetValueFrom(ctx, types.StringType, sets[i].records)
		resp.Diagnostics.Append(diags...)
		state.Records = records
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update replaces the values and the TTL.
func (r *dnsRecordResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan dnsRecordModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	defer r.wxOneClients.locks.lock(plan.ZoneID.ValueString())()

	domain, _, err := r.readZone(ctx, plan)
	if err == nil {
		err = r.write(ctx, plan, domain)
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Updating DNS Record", "Could not update "+plan.Type.ValueString()+" "+plan.FQDN.ValueString()+": "+err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *dnsRecordResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state dnsRecordModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	defer r.wxOneClients.locks.lock(state.ZoneID.ValueString())()

	domain, _, err := r.readZone(ctx, state)
	if err == nil {
		// no values: all of them
		var answer *deleteDomainZoneRRsetResponse
		answer, err = deleteDomainZoneRRset(ctx, r.wxOneClients.graphqlClient, state.ProjectID.ValueString(), state.ZoneID.ValueString(),
			relativeName(state.FQDN.ValueString(), domain), DnsRecordType(state.Type.ValueString()), []string{})
		if err == nil && answer.DeleteDomainZoneRRset != nil {
			err = refused(nil, answer.DeleteDomainZoneRRset.Code, answer.DeleteDomainZoneRRset.Err)
		}
	}
	if err != nil && !isNotFoundError(err) {
		resp.Diagnostics.AddError("Error Deleting DNS Record", "Could not delete "+state.Type.ValueString()+" "+state.FQDN.ValueString()+": "+err.Error())
	}
}

func (r *dnsRecordResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importParts(ctx, "zoneId:name:type:projectId", []string{"zone_id", "name", "type", "project_id"}, req, resp)
}
