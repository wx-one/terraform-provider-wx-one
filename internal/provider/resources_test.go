// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

func planned(address string, action plancheck.ResourceActionType) resource.ConfigPlanChecks {
	return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(address, action)}}
}

func importID(address string, attributes ...string) resource.ImportStateIdFunc {
	return func(s *terraform.State) (string, error) {
		rs := s.RootModule().Resources[address]
		if rs == nil {
			return "", fmt.Errorf("%s is not in the state", address)
		}
		var parts []string
		for _, a := range attributes {
			parts = append(parts, rs.Primary.Attributes[a])
		}
		return strings.Join(parts, ":"), nil
	}
}

func networkConfig(name, extra string) string {
	return fmt.Sprintf(`
resource "wxone_network" "main" {
  name              = %q
  project_id        = %q
  availability_zone = "wx_dus_1"
  subnets = [
    { name = "main", ip_version = "IPv4", cidr = "10.95.0.0/16" },
    { name = "second", ip_version = "IPv4", cidr = "10.96.0.0/16" },
  ]
  %s
}
`, name, testProject, extra)
}

// The subnets keep the order of the configuration, and the IPv6 subnet of the
// platform neither shows up as a difference nor replaces the network.
func TestNetworkSubnets(t *testing.T) {
	f := newFakeAPI(t)
	inOrder := resource.ComposeAggregateTestCheckFunc(
		resource.TestCheckResourceAttr("wxone_network.main", "subnets.#", "2"),
		resource.TestCheckResourceAttr("wxone_network.main", "subnets.0.name", "main"),
		resource.TestCheckResourceAttr("wxone_network.main", "subnets.0.id", "00000000-0000-4000-8000-000000000002"),
		resource.TestCheckResourceAttr("wxone_network.main", "subnets.1.name", "second"),
		resource.TestCheckResourceAttr("wxone_network.main", "subnets.1.id", "00000000-0000-4000-8000-000000000003"),
	)

	runTerraform(t, f, func(*terraform.State) error {
		if len(f.networks) != 0 {
			return errors.New("the network was not deleted")
		}
		return nil
	},
		resource.TestStep{Config: networkConfig("main", ""), Check: inOrder},
		resource.TestStep{
			PreConfig:        f.change(func() { f.addIPv6(only(t, f.networks)) }),
			Config:           networkConfig("main", ""),
			ConfigPlanChecks: planned("wxone_network.main", plancheck.ResourceActionNoop),
			Check:            inOrder,
		},
		resource.TestStep{
			Config:           networkConfig("renamed", ""),
			ConfigPlanChecks: planned("wxone_network.main", plancheck.ResourceActionUpdate),
			Check:            inOrder,
		},
		resource.TestStep{
			ResourceName:      "wxone_network.main",
			ImportState:       true,
			ImportStateIdFunc: importID("wxone_network.main", "id", "project_id"),
			ImportStateCheck: func(s []*terraform.InstanceState) error {
				if n := s[0].Attributes["subnets.#"]; n != "2" {
					return fmt.Errorf("imported %s subnets, want 2", n)
				}
				return nil
			},
		},
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.networks) }),
			Config:           networkConfig("renamed", ""),
			ConfigPlanChecks: planned("wxone_network.main", plancheck.ResourceActionCreate),
		},
	)
}

// The API answers some refusals without a GraphQL error.
func TestRefusedWithoutError(t *testing.T) {
	f := newFakeAPI(t)
	f.fail = func(operation string) *fakeError {
		if strings.HasPrefix(operation, "create") {
			return &fakeError{Message: "Bad Request"}
		}
		return nil
	}
	runTerraform(t, f, nil,
		resource.TestStep{Config: networkConfig("main", ""), ExpectError: regexp.MustCompile(`code 400: Bad\s+Request`)},
		resource.TestStep{Config: groupConfig("web", ruleHTTPS), ExpectError: regexp.MustCompile(`code 400: Bad\s+Request`)},
	)
}

func groupConfig(name, rules string) string {
	return fmt.Sprintf(`
resource "wxone_securityGroup" "web" {
  name       = %q
  project_id = %q
  rules = [%s]
}
`, name, testProject, rules)
}

const (
	ruleHTTPS = `{ name = "https", description = "", direction = "ingress", ether_type = "IPv4", priority = 1, ports = "80,443", protocol = "tcp", cidr = "0.0.0.0/0", action = "accept" },`
	ruleGRE   = `{ name = "gre", description = "tunnel", direction = "ingress", ether_type = "IPv4", priority = 2, ports = "all", protocol = "int", protocol_int = 47, cidr = "10.0.0.0/8", action = "accept" },`
	ruleOut   = `{ name = "out", description = "", direction = "egress", ether_type = "IPv6", priority = 3, ports = "all", protocol = "any", cidr = "::/0", action = "accept" },`
)

func TestSecurityGroup(t *testing.T) {
	f := newFakeAPI(t)
	const address = "wxone_securityGroup.web"

	// each rule has the ID the API gave the rule of that name
	idsMatch := func(s *terraform.State) error {
		attributes := s.RootModule().Resources[address].Primary.Attributes
		f.mu.Lock()
		defer f.mu.Unlock()
		for i, rule := range f.groups[attributes["id"]]["rules"].([]object) {
			found := false
			for j := range f.groups[attributes["id"]]["rules"].([]object) {
				found = found || attributes[fmt.Sprintf("rules.%d.id", j)] == rule["id"] &&
					attributes[fmt.Sprintf("rules.%d.name", j)] == rule["name"]
			}
			if !found {
				return fmt.Errorf("rule %d (%s) does not have its ID in the state", i, rule["name"])
			}
		}
		return nil
	}

	runTerraform(t, f, func(*terraform.State) error {
		if len(f.groups) != 0 {
			return errors.New("the security group was not deleted")
		}
		return nil
	},
		// each step also checks that a second plan is empty
		resource.TestStep{Config: groupConfig("web", ruleHTTPS+ruleGRE), Check: idsMatch},
		resource.TestStep{
			Config:           groupConfig("web2", ruleGRE+ruleOut+ruleHTTPS),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionUpdate),
			Check:            idsMatch,
		},
		resource.TestStep{Config: groupConfig("web3", ruleGRE+ruleOut+ruleHTTPS), Check: idsMatch},
		resource.TestStep{
			PreConfig:   f.change(func() { clear(f.groups) }),
			Config:      groupConfig("web4", ruleGRE),
			ExpectError: regexp.MustCompile(`(?s)does not exist any\s+more`),
		},
		resource.TestStep{
			Config: groupConfig("web4", ruleGRE),
			Taint:  []string{address},
			Check:  idsMatch,
		},
	)

	for _, call := range f.called("createSecurityGroup")[:1] {
		rules := call["rules"].([]any)
		if _, sent := rules[0].(object)["protocolInt"]; sent {
			t.Error("protocolInt was sent for a rule without protocol_int")
		}
		if got := rules[1].(object)["protocolInt"]; got != float64(47) {
			t.Errorf("protocolInt is %v, want 47", got)
		}
	}
}

func TestSecurityGroupImport(t *testing.T) {
	f := newFakeAPI(t)
	f.groups["6782c04d-62d0-4273-a523-7b3d33e60643"] = object{"rules": []object{}}

	runTerraform(t, f, nil,
		resource.TestStep{
			Config:             groupConfig("web", ruleHTTPS),
			ResourceName:       "wxone_securityGroup.web",
			ImportState:        true,
			ImportStateId:      "6782c04d-62d0-4273-a523-7b3d33e60643:" + testProject,
			ImportStatePersist: true,
		},
		resource.TestStep{
			Config:           groupConfig("web", ruleHTTPS),
			ConfigPlanChecks: planned("wxone_securityGroup.web", plancheck.ResourceActionUpdate),
			Check:            resource.TestCheckResourceAttr("wxone_securityGroup.web", "id", "6782c04d-62d0-4273-a523-7b3d33e60643"),
		},
	)
	if n := len(f.called("createSecurityGroup")); n != 0 {
		t.Errorf("the imported group was created again")
	}
}

func instanceConfig() string {
	return networkConfig("main", "") + fmt.Sprintf(`
resource "wxone_key" "key" {
  name         = "key"
  public_key   = "ssh-ed25519 x"
  project_wide = true
  project_id   = %[1]q
}
resource "wxone_instance" "vm" {
  name              = "vm"
  project_id        = %[1]q
  availability_zone = "wx_dus_1"
  flavor_id         = "11111111-0000-4000-8000-000000000000"
  image_id          = "22222222-0000-4000-8000-000000000000"
  subnet_id         = wxone_network.main.id
  ssh_keys          = [wxone_key.key.id]
}
resource "wxone_floatingIP" "ip" {
  project_id = %[1]q
}
resource "wxone_floatingIPGroup" "group" {
  floatingip_id = wxone_floatingIP.ip.id
  project_id    = %[1]q
  vms           = [{ vm_id = wxone_instance.vm.id, priority = 1 }]
}
resource "wxone_securityGroupAssociation" "web" {
  security_group_id = "33333333-0000-4000-8000-000000000000"
  project_id        = %[1]q
  vm_id             = wxone_instance.vm.id
}
`, testProject)
}

// Every resource that is imported equals the one that was created.
func TestImport(t *testing.T) {
	f := newFakeAPI(t)
	verify := func(address, identifier string, attributes ...string) resource.TestStep {
		return resource.TestStep{
			ResourceName:                         address,
			ImportState:                          true,
			ImportStateVerify:                    true,
			ImportStateVerifyIdentifierAttribute: identifier,
			ImportStateIdFunc:                    importID(address, attributes...),
		}
	}

	runTerraform(t, f, func(*terraform.State) error {
		if n := len(f.networks) + len(f.instances) + len(f.keys) + len(f.floating) + len(f.attached); n != 0 {
			return fmt.Errorf("%d objects were not deleted", n)
		}
		return nil
	},
		resource.TestStep{Config: instanceConfig()},
		verify("wxone_instance.vm", "id", "id", "project_id"),
		verify("wxone_key.key", "id", "id", "project_id"),
		verify("wxone_floatingIP.ip", "id", "id", "project_id"),
		verify("wxone_floatingIPGroup.group", "floatingip_id", "floatingip_id", "project_id"),
		verify("wxone_securityGroupAssociation.web", "id", "id", "project_id", "security_group_id", "vm_id"),
		resource.TestStep{
			ResourceName:  "wxone_floatingIP.ip",
			ImportState:   true,
			ImportStateId: "44444444-0000-4000-8000-000000000000:" + testProject,
			ExpectError:   regexp.MustCompile(`(?i)non-existent remote object`),
		},
	)
}

func TestInstanceDeletionReportsErrors(t *testing.T) {
	before := instanceDeletion
	t.Cleanup(func() { instanceDeletion = before })
	instanceDeletion = deletionWait{interval: time.Millisecond, timeout: time.Minute, maxErrors: 3}

	f := newFakeAPI(t)
	runTerraform(t, f, nil,
		resource.TestStep{Config: instanceConfig()},
		resource.TestStep{
			PreConfig: f.change(func() {
				deleted := false
				f.fail = func(operation string) *fakeError {
					deleted = deleted || operation == "deleteInstance"
					if deleted && operation == "getInstance" {
						return &fakeError{Code: "INTERNAL_SERVER_ERROR", Message: "database is away"}
					}
					return nil
				}
			}),
			Config:      instanceConfig(),
			Destroy:     true,
			ExpectError: regexp.MustCompile(`(?s)3 requests in a row failed.*database is away`),
		},
		resource.TestStep{
			// the deletion went through, the next run finds it gone
			PreConfig: f.change(func() { f.fail = nil }),
			Config:    instanceConfig(),
			Destroy:   true,
		},
	)
}

func TestWaitForDeletion(t *testing.T) {
	notFound := gqlerror.List{{Message: "Not found", Extensions: map[string]any{"code": "NOT_FOUND"}}}
	broken := errors.New("broken")
	wait := deletionWait{interval: time.Millisecond, timeout: 30 * time.Millisecond, maxErrors: 3}

	// sequence returns the errors one after the other, the last one for ever
	sequence := func(errs ...error) func(context.Context) error {
		i := -1
		return func(context.Context) error {
			i = min(i+1, len(errs)-1)
			return errs[i]
		}
	}

	for name, c := range map[string]struct {
		get  func(context.Context) error
		want string
	}{
		"gone at once":             {sequence(notFound), ""},
		"gone later":               {sequence(nil, nil, notFound), ""},
		"single errors are passed": {sequence(broken, broken, nil, broken, broken, notFound), ""},
		"errors in a row":          {sequence(nil, broken), "3 requests in a row failed, the last one with: broken"},
		"never gone":               {sequence(nil), "still not deleted after 30ms"},
		"request hangs": {func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}, "still not deleted after 30ms"},
	} {
		t.Run(name, func(t *testing.T) {
			got := ""
			if err := waitForDeletion(context.Background(), wait, c.get); err != nil {
				got = err.Error()
			}
			if got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}

	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		long := deletionWait{interval: time.Hour, timeout: time.Hour, maxErrors: 3}
		if err := waitForDeletion(ctx, long, sequence(nil)); !errors.Is(err, context.Canceled) {
			t.Errorf("got %v, want %v", err, context.Canceled)
		}
	})
}

func TestOrderSubnets(t *testing.T) {
	known := []subnetModel{
		{Name: types.StringValue("a"), CIDR: types.StringValue("10.0.0.0/24")},
		{ID: types.StringValue("2"), Name: types.StringValue("b"), CIDR: types.StringValue("10.0.1.0/24")},
	}
	v4 := IpVersionIpv4
	got := ""
	for _, s := range orderSubnets(known, []subnetModel{
		newSubnetModel("9", "a-v6", nil, "2001:db8::/64"),
		newSubnetModel("3", "c", &v4, "10.0.2.0/24"),
		newSubnetModel("2", "renamed", &v4, "10.0.1.0/24"),
		newSubnetModel("1", "a", nil, "10.0.0.0/24"),
	}) {
		got += s.ID.ValueString()
	}
	if got != "123" {
		t.Errorf("got the order %s, want 123", got)
	}
}
