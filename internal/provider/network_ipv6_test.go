// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

const network = "wxone_network.main"

func options(ipv6, inbound, strict, cidr string) resource.TestCheckFunc {
	checks := []resource.TestCheckFunc{
		resource.TestCheckResourceAttr(network, "ipv6", ipv6),
		resource.TestCheckResourceAttr(network, "ipv6_inbound", inbound),
		resource.TestCheckResourceAttr(network, "strict_sources", strict),
		resource.TestCheckResourceAttr(network, "subnets.#", "2"),
	}
	if cidr == "" {
		checks = append(checks, resource.TestCheckNoResourceAttr(network, "ipv6_cidr"))
	} else {
		checks = append(checks, resource.TestCheckResourceAttr(network, "ipv6_cidr", cidr))
	}
	return resource.ComposeAggregateTestCheckFunc(checks...)
}

const fakeCIDR = "2001:db8:1::/64"

// optionCalls are the operations that changed the network, in their order.
func (f *fakeAPI) optionCalls() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for _, c := range f.calls {
		if slices.Contains([]string{"createNetwork", "updateNetwork", "deleteNetwork", "addIPv6ToNetwork", "setNetworkIPv6Inbound", "setNetworkStrictSources"}, c.Operation) {
			names = append(names, c.Operation)
		}
	}
	return strings.Join(names, " ")
}

func (f *fakeAPI) expectCalls(t *testing.T, want string) {
	t.Helper()
	if got := f.optionCalls(); got != want {
		t.Errorf("called %q, want %q", got, want)
	}
}

func TestNetworkIPv6Create(t *testing.T) {
	f := newFakeAPI(t)
	runTerraform(t, f, nil,
		resource.TestStep{
			Config: networkConfig("main", "ipv6 = true\nipv6_inbound = true\nstrict_sources = true"),
			Check:  options("true", "true", "true", fakeCIDR),
		},
		resource.TestStep{
			ResourceName:      network,
			ImportState:       true,
			ImportStateVerify: true,
			ImportStateIdFunc: importID(network, "id", "project_id"),
			// the API has another order than the configuration
			ImportStateVerifyIgnore: []string{"subnets"},
		},
		resource.TestStep{
			Config:      networkConfig("main", "ipv6 = false"),
			ExpectError: regexp.MustCompile("IPv6 can not be removed from a network"),
		},
		// without the attributes the values stay
		resource.TestStep{
			Config:           networkConfig("main", ""),
			ConfigPlanChecks: planned(network, plancheck.ResourceActionNoop),
			Check:            options("true", "true", "true", fakeCIDR),
		},
	)
	f.expectCalls(t, "createNetwork deleteNetwork")
}

func TestNetworkIPv6Update(t *testing.T) {
	f := newFakeAPI(t)
	update := planned(network, plancheck.ResourceActionUpdate)
	runTerraform(t, f, nil,
		resource.TestStep{Config: networkConfig("main", ""), Check: options("false", "false", "false", "")},
		resource.TestStep{
			Config:           networkConfig("main", "ipv6 = true\nipv6_inbound = true"),
			ConfigPlanChecks: update,
			Check:            options("true", "true", "false", fakeCIDR),
		},
		resource.TestStep{
			Config:           networkConfig("main", "ipv6 = true\nipv6_inbound = false\nstrict_sources = true"),
			ConfigPlanChecks: update,
			Check:            options("true", "false", "true", fakeCIDR),
		},
		resource.TestStep{
			Config:           networkConfig("renamed", "ipv6 = true"),
			ConfigPlanChecks: update,
			Check:            options("true", "false", "true", fakeCIDR),
		},
	)
	f.expectCalls(t, "createNetwork addIPv6ToNetwork setNetworkIPv6Inbound setNetworkStrictSources setNetworkIPv6Inbound updateNetwork deleteNetwork")
	if v := f.called("createNetwork")[0]; v["ipv6"] != nil || v["ipv6Inbound"] != nil || v["strictSources"] != nil {
		t.Errorf("values that are not configured were sent: %v", v)
	}
}

// A network open to the outside before it has IPv6 is closed first.
func TestNetworkIPv6ClosedFirst(t *testing.T) {
	f := newFakeAPI(t)
	runTerraform(t, f, nil,
		resource.TestStep{Config: networkConfig("main", "")},
		resource.TestStep{
			PreConfig: f.change(func() { only(t, f.networks)["ipv6Inbound"] = true }),
			Config:    networkConfig("main", "ipv6 = true\nipv6_inbound = false"),
			Check:     options("true", "false", "false", fakeCIDR),
		},
	)
	f.expectCalls(t, "createNetwork setNetworkIPv6Inbound addIPv6ToNetwork deleteNetwork")
}

// What somebody sets in the console stays unless it is configured.
func TestNetworkIPv6Console(t *testing.T) {
	f := newFakeAPI(t)
	console := f.change(func() {
		n := only(t, f.networks)
		f.addIPv6(n)
		n["ipv6Inbound"] = true
		n["strictSources"] = true
	})
	runTerraform(t, f, nil,
		resource.TestStep{Config: networkConfig("main", "")},
		resource.TestStep{
			PreConfig:        console,
			Config:           networkConfig("renamed", ""),
			ConfigPlanChecks: planned(network, plancheck.ResourceActionUpdate),
			Check:            options("true", "true", "true", fakeCIDR),
		},
		// inbound is fine without ipv6 in the configuration, the network has it
		resource.TestStep{
			Config:           networkConfig("renamed", "ipv6_inbound = true"),
			ConfigPlanChecks: planned(network, plancheck.ResourceActionNoop),
		},
		// a configured value is put back
		resource.TestStep{
			Config: networkConfig("renamed", "strict_sources = false"),
			Check:  options("true", "true", "false", fakeCIDR),
		},
	)
	f.expectCalls(t, "createNetwork updateNetwork setNetworkStrictSources deleteNetwork")
}

func TestNetworkInboundNeedsIPv6(t *testing.T) {
	refused := regexp.MustCompile("Inbound IPv6 needs IPv6")
	f := newFakeAPI(t)
	runTerraform(t, f, nil,
		resource.TestStep{Config: networkConfig("main", "ipv6_inbound = true"), ExpectError: refused},
		resource.TestStep{Config: networkConfig("main", "ipv6 = false\nipv6_inbound = true"), ExpectError: refused},
		// only known when it is applied
		resource.TestStep{
			Config: `
resource "terraform_data" "off" {
  input = false
}
` + networkConfig("main", "ipv6 = terraform_data.off.output\nipv6_inbound = true"),
			ExpectError: refused,
		},
		resource.TestStep{Config: networkConfig("main", "")},
		resource.TestStep{Config: networkConfig("main", "ipv6_inbound = true"), ExpectError: refused},
	)
	f.expectCalls(t, "createNetwork deleteNetwork")
}

// A network that is replaced anyway may lose IPv6.
func TestNetworkReplacedWithoutIPv6(t *testing.T) {
	f := newFakeAPI(t)
	other := strings.ReplaceAll(networkConfig("main", "ipv6 = false"), "10.96.", "10.97.")
	runTerraform(t, f, nil,
		resource.TestStep{Config: networkConfig("main", "ipv6 = true")},
		resource.TestStep{
			Config:           other,
			ConfigPlanChecks: planned(network, plancheck.ResourceActionReplace),
			Check:            options("false", "false", "false", ""),
		},
	)
}

// A state of v0.2.5 knows none of the IPv6 attributes. Neither with nor
// without a refresh may it replace the network or plan to switch them off.
func TestNetworkStateBeforeIPv6(t *testing.T) {
	ctx := context.Background()
	f := newFakeAPI(t)
	f.networks["n"] = object{
		"id": "n", "name": "main", "availabilityZone": "wx_dus_1", "ipv6Inbound": true, "strictSources": true,
		"subnets": []object{{"id": "s", "name": "main", "ipVersion": "IPv4", "cidr": "10.95.0.0/16"}},
	}
	f.addIPv6(f.networks["n"])

	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	failOn := func(err error, diags []*tfprotov6.Diagnostic) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range diags {
			t.Fatal(d.Summary, d.Detail)
		}
	}
	dynamic := func(typ tftypes.Type, v tftypes.Value) *tfprotov6.DynamicValue {
		t.Helper()
		d, err := tfprotov6.NewDynamicValue(typ, v)
		if err != nil {
			t.Fatal(err)
		}
		return &d
	}

	text := func(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
	providerType := schemas.Provider.ValueType()
	configured, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{
		Config: dynamic(providerType, tftypes.NewValue(providerType, map[string]tftypes.Value{
			"host": text(f.URL), "username": text("test@example.com"), "password": text("test"),
		})),
	})
	failOn(err, configured.Diagnostics)

	const name = "wxone_network"
	typ, _ := schemas.ResourceSchemas[name].ValueType().(tftypes.Object)
	upgraded, err := server.UpgradeResourceState(ctx, &tfprotov6.UpgradeResourceStateRequest{
		TypeName: name,
		RawState: &tfprotov6.RawState{JSON: []byte(fmt.Sprintf(`{"id":"n","name":"main","project_id":%q,"availability_zone":"wx_dus_1",
			"subnets":[{"id":"s","name":"main","ip_version":"IPv4","cidr":"10.95.0.0/16"}]}`, testProject))},
	})
	failOn(err, upgraded.Diagnostics)
	read, err := server.ReadResource(ctx, &tfprotov6.ReadResourceRequest{TypeName: name, CurrentState: upgraded.UpgradedState})
	failOn(err, read.Diagnostics)

	attributes := func(d *tfprotov6.DynamicValue) map[string]tftypes.Value {
		t.Helper()
		v, err := d.Unmarshal(typ)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]tftypes.Value{}
		if err := v.As(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	for state, prior := range map[string]*tfprotov6.DynamicValue{"refreshed": read.NewState, "not refreshed": upgraded.UpgradedState} {
		for _, newName := range []string{"main", "renamed"} {
			t.Run(state+" "+newName, func(t *testing.T) {
				// what terraform proposes: the prior values where nothing is configured
				proposed := attributes(prior)
				proposed["name"] = text(newName)
				config := attributes(prior)
				config["name"] = text(newName)
				for _, computed := range []string{"ipv6", "ipv6_inbound", "strict_sources", "ipv6_cidr", "id"} {
					config[computed] = tftypes.NewValue(typ.AttributeTypes[computed], nil)
				}

				plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
					TypeName:         name,
					PriorState:       prior,
					ProposedNewState: dynamic(typ, tftypes.NewValue(typ, proposed)),
					Config:           dynamic(typ, tftypes.NewValue(typ, config)),
				})
				failOn(err, plan.Diagnostics)
				if len(plan.RequiresReplace) != 0 {
					t.Errorf("the network would be replaced: %v", plan.RequiresReplace)
				}

				before, after := attributes(prior), attributes(plan.PlannedState)
				for _, attribute := range []string{"ipv6", "ipv6_inbound", "strict_sources", "ipv6_cidr", "subnets"} {
					if after[attribute].IsFullyKnown() && !after[attribute].Equal(before[attribute]) {
						t.Errorf("%s is planned as %s, was %s", attribute, after[attribute], before[attribute])
					}
				}
			})
		}
	}
}
