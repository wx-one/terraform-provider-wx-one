// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	loadBalancer = "wxone_load_balancer.web"
	testVIP      = "11111111-0000-4000-8000-000000000001"
	testVM1      = "22222222-0000-4000-8000-000000000001"
	testVM2      = "22222222-0000-4000-8000-000000000002"
	testVM3      = "22222222-0000-4000-8000-000000000003"
)

// fakeRules and fakeMembers are lists that the tests look into.
func fakeRules(lb object) []object { return lb["rules"].([]object) }

func fakeBackend(lb object) object { return lb["backends"].([]object)[0] }

func fakeMembers(lb object) []object { return fakeBackend(lb)["members"].([]object) }

func fakeCheck(v object) object {
	check := object{}
	for _, key := range []string{"protocol", "port", "path", "expect", "intervalMs", "timeoutMs", "rise", "fall"} {
		check[key] = v[key]
	}
	if check["protocol"] == "http" && check["path"] == nil {
		check["path"] = "/"
	}
	return check
}

// answerLoadBalancer answers the operations on load balancers.
func (f *fakeAPI) answerLoadBalancer(operation string, v object) (answer any, failed *fakeError, found bool) {
	reply := func(msg any) (any, *fakeError, bool) {
		answer, failed := ok(msg)
		return answer, failed, true
	}
	refuse := func(message string) (any, *fakeError, bool) {
		return nil, &fakeError{Code: "BAD_REQUEST", Message: message}, true
	}

	// the load balancer that has the backend, rule or check
	var lb object
	for _, b := range f.balancers {
		backend := fakeBackend(b)
		check, _ := backend["healthCheck"].(object)
		if b["id"] == v["id"] || backend["id"] == v["backendId"] || check != nil && check["id"] == v["id"] ||
			slices.ContainsFunc(fakeRules(b), func(r object) bool { return r["id"] == v["id"] }) {
			lb = b
		}
	}

	switch operation {
	case "createLoadBalancer":
		id := f.newID()
		members := []object{}
		for _, m := range v["members"].([]any) {
			member := m.(object)
			members = append(members, object{"vmId": member["vmId"], "weight": member["weight"], "disabled": false})
		}
		rules := []object{}
		for _, port := range v["ports"].([]any) {
			rules = append(rules, object{"id": f.newID(), "frontendPort": port})
		}
		// the API has an order of its own
		slices.Reverse(members)
		slices.Reverse(rules)
		check := fakeCheck(v["healthCheck"].(object))
		check["id"] = f.newID()
		f.balancers[id] = object{
			"id": id, "name": v["name"],
			"frontendIPs": []object{{"id": f.newID(), "floatingIPId": v["floatingIPId"]}},
			"backends":    []object{{"id": f.newID(), "members": members, "healthCheck": check}},
			"rules":       rules,
		}
		return reply(f.balancers[id])
	case "getLoadBalancer", "deleteLoadBalancer", "addVmsToLoadBalancerBackend", "removeVmsFromLoadBalancerBackend",
		"updateLoadBalancerBackendMember", "createLoadBalancerRule", "deleteLoadBalancerRule",
		"createLoadBalancerHealthCheck", "updateLoadBalancerHealthCheck":
		if lb == nil {
			return nil, errNotFound, true
		}
	default:
		return nil, nil, false
	}

	backend := fakeBackend(lb)
	switch operation {
	case "getLoadBalancer":
		return reply(lb)
	case "deleteLoadBalancer":
		delete(f.balancers, lb["id"].(string))
	case "addVmsToLoadBalancerBackend":
		for _, vm := range v["vms"].([]any) {
			backend["members"] = append(fakeMembers(lb), object{"vmId": vm, "weight": 100, "disabled": false})
		}
	case "removeVmsFromLoadBalancerBackend":
		backend["members"] = slices.DeleteFunc(fakeMembers(lb), func(m object) bool { return slices.Contains(v["vms"].([]any), m["vmId"]) })
		if len(fakeMembers(lb)) == 0 {
			return refuse("a load balancer needs a member")
		}
	case "updateLoadBalancerBackendMember":
		for _, m := range fakeMembers(lb) {
			if m["vmId"] == v["vmId"] {
				m["weight"], m["disabled"] = v["weight"], v["disabled"]
				return reply(m)
			}
		}
		return nil, errNotFound, true
	case "createLoadBalancerRule":
		if len(fakeRules(lb)) >= maxLoadBalancerPorts {
			return refuse("ports: 1..8 ports per load balancer")
		}
		rule := object{"id": f.newID(), "frontendPort": v["port"]}
		lb["rules"] = append(fakeRules(lb), rule)
		return reply(rule)
	case "deleteLoadBalancerRule":
		lb["rules"] = slices.DeleteFunc(fakeRules(lb), func(r object) bool { return r["id"] == v["id"] })
		if len(fakeRules(lb)) == 0 {
			return refuse("a load balancer needs a port")
		}
	default:
		check := fakeCheck(v)
		check["id"] = f.newID()
		backend["healthCheck"] = check
		return reply(check)
	}
	return reply("done")
}

func balancerConfig(ports, members, extra string) string {
	return fmt.Sprintf(`
resource "wxone_load_balancer" "web" {
  project_id     = %q
  name           = "web"
  floating_ip_id = %q
  ports          = [%s]
  members        = [%s]
  %s
}
`, testProject, testVIP, ports, members, extra)
}

func member(id, extra string) string {
	return fmt.Sprintf("{ vm_id = %q%s }", id, extra)
}

func (f *fakeAPI) balancersGone(*terraform.State) error {
	if len(f.balancers) > 0 {
		return fmt.Errorf("left behind: %v", f.balancers)
	}
	return nil
}

func TestLoadBalancer(t *testing.T) {
	f := newFakeAPI(t)
	two := member(testVM1, "") + "," + member(testVM2, ", weight = 200")
	var firstID any

	runTerraform(t, f, f.balancersGone,
		resource.TestStep{
			Config: balancerConfig("443, 80", two, ""),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(loadBalancer, "ports.0", "443"),
				resource.TestCheckResourceAttr(loadBalancer, "members.0.weight", "100"),
				resource.TestCheckResourceAttr(loadBalancer, "members.1.weight", "200"),
				resource.TestCheckNoResourceAttr(loadBalancer, "health_check"),
				func(*terraform.State) error {
					lb := only(t, f.balancers)
					firstID = lb["id"]
					if check := fakeBackend(lb)["healthCheck"].(object); check["protocol"] != "tcp" || fmt.Sprint(check["port"]) != "443" {
						return fmt.Errorf("the default check is %v", check)
					}
					return nil
				},
			),
		},
		resource.TestStep{
			ResourceName: loadBalancer, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: importID(loadBalancer, "id", "project_id"),
			// an import knows no order
			ImportStateVerifyIgnore: []string{"ports", "members", "health_check"},
		},
		// everything that can change in place at once
		resource.TestStep{
			Config: balancerConfig("80, 8443", member(testVM3, "")+","+member(testVM2, ", disabled = true"),
				`health_check = { protocol = "http", port = 80, path = "/healthz", expect = 204, interval_ms = 1000, timeout_ms = 500, rise = 2, fall = 4 }`),
			ConfigPlanChecks: planned(loadBalancer, plancheck.ResourceActionUpdate),
			Check: func(*terraform.State) error {
				lb := only(t, f.balancers)
				if lb["id"] != firstID {
					return fmt.Errorf("the load balancer was replaced")
				}
				if n := len(fakeMembers(lb)); n != 2 {
					return fmt.Errorf("%d members, want 2", n)
				}
				return nil
			},
		},
		// http without a path is the same as with /
		resource.TestStep{Config: balancerConfig("80", member(testVM2, ""), `health_check = { protocol = "http", port = 80 }`)},
		// changed in the console
		resource.TestStep{
			PreConfig: f.change(func() {
				lb := only(t, f.balancers)
				fakeMembers(lb)[0]["weight"] = 7
				fakeBackend(lb)["healthCheck"].(object)["port"] = 81
			}),
			Config:           balancerConfig("80", member(testVM2, ""), ""),
			ConfigPlanChecks: planned(loadBalancer, plancheck.ResourceActionUpdate),
			Check: func(*terraform.State) error {
				if check := fakeBackend(only(t, f.balancers))["healthCheck"].(object); check["protocol"] != "tcp" {
					return fmt.Errorf("the check is %v, want the default", check)
				}
				return nil
			},
		},
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.balancers) }),
			Config:           balancerConfig("80", member(testVM2, ""), ""),
			ConfigPlanChecks: planned(loadBalancer, plancheck.ResourceActionCreate),
		},
		resource.TestStep{
			Config:           strings.Replace(balancerConfig("80", member(testVM2, ""), ""), `"web"`+"\n  floating", `"www"`+"\n  floating", 1),
			ConfigPlanChecks: planned(loadBalancer, plancheck.ResourceActionReplace),
		},
	)
}

// With all ports in use an old one has to go before a new one comes.
func TestLoadBalancerAllPorts(t *testing.T) {
	f := newFakeAPI(t)
	runTerraform(t, f, f.balancersGone,
		resource.TestStep{Config: balancerConfig("1, 2, 3, 4, 5, 6, 7, 8", member(testVM1, ""), "")},
		resource.TestStep{Config: balancerConfig("11, 12, 13, 14, 15, 16, 17, 18", member(testVM1, ""), "")},
	)
}

func TestLoadBalancerCreatedWithDisabledMember(t *testing.T) {
	f := newFakeAPI(t)
	runTerraform(t, f, f.balancersGone, resource.TestStep{
		Config: balancerConfig("80", member(testVM1, "")+","+member(testVM2, ", disabled = true"), ""),
		Check: func(*terraform.State) error {
			for _, m := range fakeMembers(only(t, f.balancers)) {
				if m["disabled"] != (m["vmId"] == testVM2) {
					return fmt.Errorf("wrong member disabled: %v", m)
				}
			}
			return nil
		},
	})
}

func TestLoadBalancerUnavailable(t *testing.T) {
	f := newFakeAPI(t)
	f.fail = func(operation string) *fakeError {
		if operation == "createLoadBalancer" {
			return &fakeError{Code: "INTERNAL_SERVER_ERROR", Message: "Load balancers are not available in this region yet."}
		}
		return nil
	}
	runTerraform(t, f, f.balancersGone, resource.TestStep{
		Config:      balancerConfig("80", member(testVM1, ""), ""),
		ExpectError: regexp.MustCompile(`not\s+available\s+in\s+this\s+region\s+yet`),
	})
}

func TestLoadBalancerRefused(t *testing.T) {
	one := member(testVM1, "")
	for name, test := range map[string]struct{ config, wanted string }{
		"twice":    {balancerConfig("80", one+","+one, ""), "Member given twice"},
		"no vm":    {balancerConfig("80", "", ""), "at least 1"},
		"ports":    {balancerConfig("1,2,3,4,5,6,7,8,9", one, ""), "at most 8"},
		"same":     {balancerConfig("80, 80", one, ""), "(?i)duplicate"},
		"port":     {balancerConfig("70000", one, ""), "between 1 and 65535"},
		"weight":   {balancerConfig("80", member(testVM1, ", weight = 0"), ""), "between 1 and 1000"},
		"tcp path": {balancerConfig("80", one, `health_check = { protocol = "tcp", port = 80, path = "/" }`), "needs the protocol http"},
		"timeout":  {balancerConfig("80", one, `health_check = { protocol = "tcp", port = 80, timeout_ms = 200 }`), "at most\\s+interval_ms"},
	} {
		t.Run(name, func(t *testing.T) {
			runTerraform(t, newFakeAPI(t), nil, resource.TestStep{Config: test.config, ExpectError: regexp.MustCompile(test.wanted)})
		})
	}
}
