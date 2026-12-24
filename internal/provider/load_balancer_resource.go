// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	maxLoadBalancerPorts    = 8
	maxMemberWeight         = 1000
	defaultMemberWeight     = 100
	defaultHealthIntervalMs = 100
)

var (
	_ resource.Resource                   = &loadBalancerResource{}
	_ resource.ResourceWithConfigure      = &loadBalancerResource{}
	_ resource.ResourceWithImportState    = &loadBalancerResource{}
	_ resource.ResourceWithValidateConfig = &loadBalancerResource{}
)

// NewLoadBalancerResource is a helper function to simplify the provider implementation.
func NewLoadBalancerResource() resource.Resource {
	return &loadBalancerResource{}
}

type loadBalancerResource struct {
	clientResource
}

type loadBalancerModel struct {
	ID           types.String         `tfsdk:"id"`
	ProjectID    types.String         `tfsdk:"project_id"`
	Name         types.String         `tfsdk:"name"`
	FloatingIPID types.String         `tfsdk:"floating_ip_id"`
	Ports        []types.Int64        `tfsdk:"ports"`
	Members      []loadBalancerMember `tfsdk:"members"`
	HealthCheck  *healthCheckModel    `tfsdk:"health_check"`
}

type loadBalancerMember struct {
	VMID     types.String `tfsdk:"vm_id"`
	Weight   types.Int64  `tfsdk:"weight"`
	Disabled types.Bool   `tfsdk:"disabled"`
}

type healthCheckModel struct {
	Protocol   types.String `tfsdk:"protocol"`
	Port       types.Int64  `tfsdk:"port"`
	Path       types.String `tfsdk:"path"`
	Expect     types.Int64  `tfsdk:"expect"`
	IntervalMs types.Int64  `tfsdk:"interval_ms"`
	TimeoutMs  types.Int64  `tfsdk:"timeout_ms"`
	Rise       types.Int64  `tfsdk:"rise"`
	Fall       types.Int64  `tfsdk:"fall"`
}

// Metadata returns the resource type name.
func (r *loadBalancerResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_load_balancer"
}

// Schema defines the schema for the resource.
func (r *loadBalancerResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	port := int64validator.Between(1, 65535)

	resp.Schema = schema.Schema{
		Description: "Manages a TCP load balancer. Load balancers are being introduced: until they are available in your region, " +
			"the API refuses to create one and says so.",
		MarkdownDescription: `Manages a TCP load balancer.

~> **Availability** Load balancers are being introduced. Until they are available in your region, the API refuses to create one with the message ` + "`Load balancers are not available in this region yet.`" + `

The load balancer passes the packets on unchanged, and the instances answer the clients directly. So every member

- needs the floating IP as an address on its loopback interface and must not answer ARP for it, see the ` + "`user_data`" + ` in the example,
- serves the same ports as the load balancer, there is no translation of ports,
- sees the addresses of the clients. Its security groups have to let them in.

A client stays on the same member as long as the members do not change. An instance can be a member of one load balancer only.

To replace or remove an instance that is a member, set ` + "`create_before_destroy`" + ` in its ` + "`lifecycle`" + `: the load balancer has to let go of the old one before it can be deleted.`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description:   "ID of the load balancer in UUID format.",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				Description:   "Project id of the load balancer.",
				Required:      true,
				PlanModifiers: replace,
			},
			"name": schema.StringAttribute{
				Description:   "Name of the load balancer. Another name replaces it.",
				Required:      true,
				PlanModifiers: replace,
				Validators:    []validator.String{stringvalidator.RegexMatches(regexp.MustCompile(`^\S(.*\S)?$`), "must not be empty, nor start or end with a space")},
			},
			"floating_ip_id": schema.StringAttribute{
				Description:   "ID of the floating IP that the load balancer answers on. It must not be attached to an instance. Another one replaces the load balancer.",
				Required:      true,
				PlanModifiers: replace,
			},
			"ports": schema.ListAttribute{
				Description: fmt.Sprintf("TCP ports, at most %d.", maxLoadBalancerPorts),
				ElementType: types.Int64Type,
				Required:    true,
				Validators: []validator.List{
					listvalidator.SizeBetween(1, maxLoadBalancerPorts),
					listvalidator.UniqueValues(),
					listvalidator.ValueInt64sAre(port),
				},
			},
			"members": schema.ListNestedAttribute{
				Description: "Instances behind the load balancer.",
				Required:    true,
				Validators:  []validator.List{listvalidator.SizeAtLeast(1)},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"vm_id": schema.StringAttribute{
							Description: "ID of the instance.",
							Required:    true,
						},
						"weight": schema.Int64Attribute{
							Description: fmt.Sprintf("Share of the clients that the instance gets compared to the others, from 1 to %d. %d by default.", maxMemberWeight, defaultMemberWeight),
							Optional:    true,
							Computed:    true,
							Default:     int64default.StaticInt64(defaultMemberWeight),
							Validators:  []validator.Int64{int64validator.Between(1, maxMemberWeight)},
						},
						"disabled": schema.BoolAttribute{
							Description: "Whether the instance gets no new clients, e.g. before maintenance. false by default.",
							Optional:    true,
							Computed:    true,
							Default:     booldefault.StaticBool(false),
						},
					},
				},
			},
			"health_check": schema.SingleNestedAttribute{
				Description: "How to find out whether a member is up. A TCP connection to the first port by default.",
				Optional:    true,
				Attributes: map[string]schema.Attribute{
					"protocol": schema.StringAttribute{
						Description: "tcp for a connection, http for a request.",
						Required:    true,
						Validators:  []validator.String{stringvalidator.OneOf("tcp", "http")},
					},
					"port": schema.Int64Attribute{
						Description: "Port on the instance.",
						Required:    true,
						Validators:  []validator.Int64{port},
					},
					"path": schema.StringAttribute{
						Description: "Path of the request, only with http. / by default.",
						Optional:    true,
						Validators:  []validator.String{stringvalidator.RegexMatches(regexp.MustCompile(`^/[\x21-\x7e]{0,126}$`), "must start with / and have no spaces and at most 127 characters")},
					},
					"expect": schema.Int64Attribute{
						Description: "Expected HTTP status, only with http. 200 by default.",
						Optional:    true,
						Validators:  []validator.Int64{int64validator.Between(100, 599)},
					},
					"interval_ms": schema.Int64Attribute{
						Description: fmt.Sprintf("Milliseconds between two checks, from 10 to 60000. %d by default.", defaultHealthIntervalMs),
						Optional:    true,
						Validators:  []validator.Int64{int64validator.Between(10, 60000)},
					},
					"timeout_ms": schema.Int64Attribute{
						Description: "Milliseconds to wait for an answer, at most interval_ms. 80 % of it by default.",
						Optional:    true,
						Validators:  []validator.Int64{int64validator.Between(10, 60000)},
					},
					"rise": schema.Int64Attribute{
						Description: "Successful checks in a row before a member is up, 3 by default.",
						Optional:    true,
						Validators:  []validator.Int64{int64validator.Between(1, 100)},
					},
					"fall": schema.Int64Attribute{
						Description: "Failed checks in a row before a member is down, 2 by default.",
						Optional:    true,
						Validators:  []validator.Int64{int64validator.Between(1, 100)},
					},
				},
			},
		},
	}
}

// ValidateConfig checks what depends on more than one value.
func (r *loadBalancerResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var members types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("members"), &members)...)
	seen := map[string]bool{}
	for i, element := range members.Elements() {
		member, ok := element.(types.Object)
		if !ok || member.IsUnknown() {
			continue
		}
		id, ok := member.Attributes()["vm_id"].(types.String)
		if !ok || id.IsUnknown() || id.IsNull() {
			continue
		}
		if seen[id.ValueString()] {
			resp.Diagnostics.AddAttributeError(path.Root("members").AtListIndex(i), "Member given twice", "The instance "+id.ValueString()+" is a member already.")
		}
		seen[id.ValueString()] = true
	}

	var object types.Object
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("health_check"), &object)...)
	if resp.Diagnostics.HasError() || object.IsNull() || object.IsUnknown() {
		return
	}
	var check healthCheckModel
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("health_check"), &check)...)

	if check.Protocol.ValueString() == "tcp" {
		for name, null := range map[string]bool{"path": check.Path.IsNull(), "expect": check.Expect.IsNull()} {
			if !null {
				resp.Diagnostics.AddAttributeError(path.Root("health_check").AtName(name), "Invalid health check", name+" needs the protocol http.")
			}
		}
	}
	interval := int64(defaultHealthIntervalMs)
	if !check.IntervalMs.IsNull() {
		interval = check.IntervalMs.ValueInt64()
	}
	if !check.IntervalMs.IsUnknown() && check.TimeoutMs.ValueInt64() > interval {
		resp.Diagnostics.AddAttributeError(path.Root("health_check").AtName("timeout_ms"), "Invalid health check",
			fmt.Sprintf("timeout_ms is %d and has to be at most interval_ms, which is %d.", check.TimeoutMs.ValueInt64(), interval))
	}
}

func intPointer(value types.Int64) *int {
	if value.IsNull() || value.IsUnknown() {
		return nil
	}
	n := int(value.ValueInt64())
	return &n
}

func int64FromPointer(value *int) types.Int64 {
	if value == nil {
		return types.Int64Null()
	}
	return types.Int64Value(int64(*value))
}

// check is the configured health check, or the default one.
func (m loadBalancerModel) check() healthCheckModel {
	if m.HealthCheck != nil {
		return *m.HealthCheck
	}
	check := healthCheckModel{Protocol: types.StringValue("tcp")}
	if len(m.Ports) > 0 {
		check.Port = m.Ports[0]
	}
	return check
}

// same says whether two checks do the same.
func (c healthCheckModel) same(other healthCheckModel) bool {
	normalized := func(c healthCheckModel) healthCheckModel {
		if c.Protocol.ValueString() == "http" && c.Path.IsNull() {
			c.Path = types.StringValue("/")
		}
		return c
	}
	return normalized(c) == normalized(other)
}

// loadBalancerState is the load balancer as the API has it.
type loadBalancerState struct {
	name         string
	floatingIPID *string
	frontendID   string
	backendID    string
	// rules are the IDs of the rules by their port
	rules   map[int64]string
	ports   []int64
	members []loadBalancerMember
	checkID string
	check   *healthCheckModel
}

func (r *loadBalancerResource) read(ctx context.Context, id, projectID string) (loadBalancerState, error) {
	state := loadBalancerState{rules: map[int64]string{}}
	answer, err := getLoadBalancer(ctx, r.wxOneClients.graphqlClient, id, projectID)
	if err != nil {
		return state, err
	}
	if answer.GetLoadBalancer == nil || answer.GetLoadBalancer.Msg == nil {
		return state, errors.New("the API returned no load balancer")
	}

	msg := answer.GetLoadBalancer.Msg
	state.name = msg.Name
	if len(msg.FrontendIPs) > 0 {
		state.frontendID = msg.FrontendIPs[0].Id
		state.floatingIPID = msg.FrontendIPs[0].FloatingIPId
	}
	for _, rule := range msg.Rules {
		state.rules[int64(rule.FrontendPort)] = rule.Id
		state.ports = append(state.ports, int64(rule.FrontendPort))
	}
	slices.Sort(state.ports)
	if len(msg.Backends) > 0 {
		backend := msg.Backends[0]
		state.backendID = backend.Id
		for _, member := range backend.Members {
			state.members = append(state.members, loadBalancerMember{
				VMID:     types.StringValue(member.VmId),
				Weight:   types.Int64Value(int64(member.Weight)),
				Disabled: types.BoolValue(member.Disabled),
			})
		}
		if hc := backend.HealthCheck; hc != nil {
			state.checkID = hc.Id
			state.check = &healthCheckModel{
				Protocol:   types.StringValue(string(hc.Protocol)),
				Port:       types.Int64Value(int64(hc.Port)),
				Path:       types.StringPointerValue(hc.Path),
				Expect:     int64FromPointer(hc.Expect),
				IntervalMs: int64FromPointer(hc.IntervalMs),
				TimeoutMs:  int64FromPointer(hc.TimeoutMs),
				Rise:       int64FromPointer(hc.Rise),
				Fall:       int64FromPointer(hc.Fall),
			}
		}
	}
	return state, nil
}

// inOrder returns the found values in the order of the known ones, followed
// by the rest. The API has an order of its own.
func inOrder[T any](known, found []T, same func(a, b T) bool) []T {
	rest := slices.Clone(found)
	ordered := make([]T, 0, len(found))
	for _, k := range known {
		if i := slices.IndexFunc(rest, func(f T) bool { return same(k, f) }); i >= 0 {
			ordered = append(ordered, rest[i])
			rest = slices.Delete(rest, i, i+1)
		}
	}
	return append(ordered, rest...)
}

func sameMember(a, b loadBalancerMember) bool { return a.VMID.Equal(b.VMID) }

// Create creates the resource and sets the initial Terraform state.
func (r *loadBalancerResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan loadBalancerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ports := make([]int, 0, len(plan.Ports))
	for _, port := range plan.Ports {
		ports = append(ports, int(port.ValueInt64()))
	}
	members := make([]*LoadBalancerMemberInput, 0, len(plan.Members))
	for _, member := range plan.Members {
		members = append(members, &LoadBalancerMemberInput{VmId: member.VMID.ValueString(), Weight: intPointer(member.Weight)})
	}
	check := plan.check()

	answer, err := createLoadBalancer(ctx, r.wxOneClients.graphqlClient, plan.ProjectID.ValueString(), plan.Name.ValueString(),
		plan.FloatingIPID.ValueString(), ports, members, &LoadBalancerHealthCheckInput{
			Protocol:   HealthCheckProtocol(check.Protocol.ValueString()),
			Port:       int(check.Port.ValueInt64()),
			Path:       check.Path.ValueStringPointer(),
			Expect:     intPointer(check.Expect),
			IntervalMs: intPointer(check.IntervalMs),
			TimeoutMs:  intPointer(check.TimeoutMs),
			Rise:       intPointer(check.Rise),
			Fall:       intPointer(check.Fall),
		})
	if err == nil && (answer.CreateLoadBalancer == nil || answer.CreateLoadBalancer.Msg == nil) {
		err = errors.New("the API returned no load balancer")
		if answer.CreateLoadBalancer != nil {
			err = noContentError(answer.CreateLoadBalancer.Code, answer.CreateLoadBalancer.Err)
		}
	}
	if err != nil {
		resp.Diagnostics.AddError("Error creating load balancer", "Could not create the load balancer "+plan.Name.ValueString()+": "+err.Error())
		return
	}

	plan.ID = types.StringValue(answer.CreateLoadBalancer.Msg.Id)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)

	// a member can only be disabled once it is there
	if !slices.ContainsFunc(plan.Members, func(m loadBalancerMember) bool { return m.Disabled.ValueBool() }) {
		return
	}
	if err := r.apply(ctx, plan); err != nil {
		resp.Diagnostics.AddError("Error creating load balancer", "The load balancer "+plan.Name.ValueString()+" was created, but not all of its members could be disabled: "+err.Error())
	}
}

// apply brings the load balancer to the plan, one step after the other. In
// between it always has members and ports to work with: new ones come before
// the old ones go.
func (r *loadBalancerResource) apply(ctx context.Context, plan loadBalancerModel) error {
	client, projectID := r.wxOneClients.graphqlClient, plan.ProjectID.ValueString()

	current, err := r.read(ctx, plan.ID.ValueString(), projectID)
	if err != nil {
		return err
	}
	if current.frontendID == "" || current.backendID == "" {
		return errors.New("the load balancer has no floating IP or no group of members any more, it has to be replaced")
	}

	// members
	var added, removed []string
	for _, member := range plan.Members {
		if !slices.ContainsFunc(current.members, func(m loadBalancerMember) bool { return sameMember(m, member) }) {
			added = append(added, member.VMID.ValueString())
			current.members = append(current.members, loadBalancerMember{VMID: member.VMID, Weight: types.Int64Value(defaultMemberWeight), Disabled: types.BoolValue(false)})
		}
	}
	if len(added) > 0 {
		answer, err := addVmsToLoadBalancerBackend(ctx, client, projectID, current.backendID, added)
		if err == nil && answer.AddVmsToLoadBalancerBackend != nil {
			err = refused(nil, answer.AddVmsToLoadBalancerBackend.Code, answer.AddVmsToLoadBalancerBackend.Err)
		}
		if err != nil {
			return fmt.Errorf("adding members: %w", err)
		}
	}
	for _, member := range current.members {
		i := slices.IndexFunc(plan.Members, func(m loadBalancerMember) bool { return sameMember(m, member) })
		if i < 0 {
			removed = append(removed, member.VMID.ValueString())
			continue
		}
		wanted := plan.Members[i]
		if wanted == member {
			continue
		}
		answer, err := updateLoadBalancerBackendMember(ctx, client, projectID, current.backendID, member.VMID.ValueString(), int(wanted.Weight.ValueInt64()), wanted.Disabled.ValueBool())
		if err == nil && answer.UpdateLoadBalancerBackendMember != nil {
			err = refused(nil, answer.UpdateLoadBalancerBackendMember.Code, answer.UpdateLoadBalancerBackendMember.Err)
		}
		if err != nil {
			return fmt.Errorf("changing the member %s: %w", member.VMID.ValueString(), err)
		}
	}
	if len(removed) > 0 {
		answer, err := removeVmsFromLoadBalancerBackend(ctx, client, projectID, current.backendID, removed)
		if err == nil && answer.RemoveVmsFromLoadBalancerBackend != nil {
			err = refused(nil, answer.RemoveVmsFromLoadBalancerBackend.Code, answer.RemoveVmsFromLoadBalancerBackend.Err)
		}
		if err != nil {
			return fmt.Errorf("removing members: %w", err)
		}
	}

	if err := r.applyPorts(ctx, plan, current); err != nil {
		return err
	}

	// health check
	check := plan.check()
	if current.check != nil && current.check.same(check) {
		return nil
	}
	protocol, port := HealthCheckProtocol(check.Protocol.ValueString()), int(check.Port.ValueInt64())
	if current.checkID == "" {
		_, err = createLoadBalancerHealthCheck(ctx, client, projectID, current.backendID, protocol, port, check.Path.ValueStringPointer(),
			intPointer(check.Expect), intPointer(check.IntervalMs), intPointer(check.TimeoutMs), intPointer(check.Rise), intPointer(check.Fall))
	} else {
		_, err = updateLoadBalancerHealthCheck(ctx, client, current.checkID, projectID, protocol, port, check.Path.ValueStringPointer(),
			intPointer(check.Expect), intPointer(check.IntervalMs), intPointer(check.TimeoutMs), intPointer(check.Rise), intPointer(check.Fall))
	}
	if err != nil {
		return fmt.Errorf("changing the health check: %w", err)
	}
	return nil
}

func (r *loadBalancerResource) applyPorts(ctx context.Context, plan loadBalancerModel, current loadBalancerState) error {
	client, projectID := r.wxOneClients.graphqlClient, plan.ProjectID.ValueString()

	var added, removed []int64
	for _, port := range plan.Ports {
		if current.rules[port.ValueInt64()] == "" {
			added = append(added, port.ValueInt64())
		}
	}
	for _, port := range current.ports {
		if !slices.Contains(plan.Ports, types.Int64Value(port)) {
			removed = append(removed, port)
		}
	}

	count := len(current.ports)
	remove := func() error {
		port := removed[0]
		removed = removed[1:]
		count--
		answer, err := deleteLoadBalancerRule(ctx, client, current.rules[port], projectID)
		if err == nil && answer.DeleteLoadBalancerRule != nil {
			err = refused(nil, answer.DeleteLoadBalancerRule.Code, answer.DeleteLoadBalancerRule.Err)
		}
		if err != nil {
			return fmt.Errorf("removing the port %d: %w", port, err)
		}
		return nil
	}

	for _, port := range added {
		if count >= maxLoadBalancerPorts && len(removed) > 0 {
			if err := remove(); err != nil {
				return err
			}
		}
		answer, err := createLoadBalancerRule(ctx, client, projectID, current.frontendID, current.backendID, int(port))
		if err == nil && answer.CreateLoadBalancerRule != nil {
			err = refused(nil, answer.CreateLoadBalancerRule.Code, answer.CreateLoadBalancerRule.Err)
		}
		if err != nil {
			return fmt.Errorf("adding the port %d: %w", port, err)
		}
		count++
	}
	for len(removed) > 0 {
		if err := remove(); err != nil {
			return err
		}
	}
	return nil
}

// Read refreshes the Terraform state with the latest data.
func (r *loadBalancerResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state loadBalancerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	current, err := r.read(ctx, state.ID.ValueString(), state.ProjectID.ValueString())
	if isNotFoundError(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Reading WX-ONE", "Could not read the load balancer ID "+state.ID.ValueString()+": "+err.Error())
		return
	}

	state.Name = types.StringValue(current.name)
	state.FloatingIPID = types.StringPointerValue(current.floatingIPID)

	ports := make([]types.Int64, 0, len(current.ports))
	for _, port := range current.ports {
		ports = append(ports, types.Int64Value(port))
	}
	state.Ports = inOrder(state.Ports, ports, func(a, b types.Int64) bool { return a.Equal(b) })
	state.Members = inOrder(state.Members, current.members, sameMember)

	// a check that does what is known already stays as it is written
	if current.check != nil && !current.check.same(state.check()) {
		state.HealthCheck = current.check
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// Update changes ports, members and the health check of the load balancer.
func (r *loadBalancerResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan loadBalancerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.apply(ctx, plan); err != nil {
		resp.Diagnostics.AddError("Error Updating Load Balancer", "Could not update the load balancer "+plan.Name.ValueString()+": "+err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *loadBalancerResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state loadBalancerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	answer, err := deleteLoadBalancer(ctx, r.wxOneClients.graphqlClient, state.ID.ValueString(), state.ProjectID.ValueString())
	if isNotFoundError(err) {
		return
	}
	if err == nil && answer.DeleteLoadBalancer != nil {
		err = refused(nil, answer.DeleteLoadBalancer.Code, answer.DeleteLoadBalancer.Err)
	}
	if err != nil {
		resp.Diagnostics.AddError("Error Deleting Load Balancer", "Could not delete the load balancer "+state.Name.ValueString()+": "+err.Error())
	}
}

func (r *loadBalancerResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importByID(ctx, "id", req, resp)
}
