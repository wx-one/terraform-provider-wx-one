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

// answerDNS answers the operations on zones and records.
func (f *fakeAPI) answerDNS(operation string, v object) (answer any, failed *fakeError, found bool) {
	id, _ := v["id"].(string)
	if id == "" {
		id, _ = v["zoneId"].(string)
	}
	reply := func(msg any) (any, *fakeError, bool) {
		answer, failed := ok(msg)
		return answer, failed, true
	}
	zone := f.zones[id]

	switch operation {
	case "createDomainZone":
		id = f.newID()
		f.zones[id] = object{"id": id, "domain": v["domain"], "ns1": "a" + id[34:] + ".ns.example", "ns2": "b" + id[34:] + ".ns.example",
			"status": "pending", "dnssecEnabled": false, "dnssecData": nil}
		return reply(f.zones[id])
	case "getDomainZone", "deleteDomainZone", "enableDnssecForDomainZone", "disableDnssecForDomainZone",
		"getDomainZoneRecords", "upsertDomainZoneRRset", "deleteDomainZoneRRset":
		if zone == nil {
			return nil, errNotFound, true
		}
	default:
		return nil, nil, false
	}

	name, _ := v["name"].(string)
	name = strings.TrimSuffix(name, ".")
	same := func(r object) bool { return r["name"] == name && r["type"] == v["recordType"] }

	switch operation {
	case "getDomainZone":
		return reply(zone)
	case "deleteDomainZone":
		delete(f.zones, id)
		delete(f.records, id)
		return reply("Domain zone deleted")
	case "enableDnssecForDomainZone":
		if zone["status"] != "active" {
			return nil, &fakeError{Code: "CONFLICT", Message: "Domain zone not active"}, true
		}
		zone["dnssecEnabled"] = true
		zone["dnssecData"] = []object{{"active": true, "keytype": "csk", "ds": []string{"4711 13 2 abcdef", "4711 13 4 fedcba"}}}
		return reply(object{"enabled": true})
	case "disableDnssecForDomainZone":
		zone["dnssecEnabled"] = false
		zone["dnssecData"] = nil
		return reply(object{"enabled": false})
	case "getDomainZoneRecords":
		return reply(f.records[id])
	case "upsertDomainZoneRRset":
		f.records[id] = append(slices.DeleteFunc(f.records[id], same),
			object{"name": name, "type": v["recordType"], "ttl": v["ttl"], "records": v["records"]})
		return reply(object{"name": name})
	default:
		f.records[id] = slices.DeleteFunc(f.records[id], same)
		return reply(object{"name": name})
	}
}

func (f *fakeAPI) onlyZone(t *testing.T) object {
	t.Helper()
	return only(t, f.zones)
}

func (f *fakeAPI) zoneID(t *testing.T) string {
	t.Helper()
	id, _ := f.onlyZone(t)["id"].(string)
	return id
}

func zoneConfig(extra string) string {
	return fmt.Sprintf(`
resource "wxone_dns_zone" "main" {
  project_id = %q
  domain     = "example.com"
  %s
}
`, testProject, extra)
}

func recordConfig(name, recordType, extra string, records ...string) string {
	for i := range records {
		records[i] = fmt.Sprintf("%q", records[i])
	}
	return zoneConfig("") + fmt.Sprintf(`
resource "wxone_dns_record" "main" {
  project_id = %q
  zone_id    = wxone_dns_zone.main.id
  name       = %q
  type       = %q
  records    = [%s]
  %s
}
`, testProject, name, recordType, strings.Join(records, ", "), extra)
}

const (
	dnsZone   = "wxone_dns_zone.main"
	dnsRecord = "wxone_dns_record.main"
)

func (f *fakeAPI) dnsGone(_ *terraform.State) error {
	if len(f.zones) > 0 || len(f.records) > 0 {
		return fmt.Errorf("left behind: zones %v, records %v", f.zones, f.records)
	}
	return nil
}

func TestDNSZone(t *testing.T) {
	f := newFakeAPI(t)
	var firstID string

	runTerraform(t, f, f.dnsGone,
		resource.TestStep{
			Config: zoneConfig(""),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(dnsZone, "status", "pending"),
				resource.TestCheckResourceAttr(dnsZone, "dnssec", "false"),
				resource.TestCheckResourceAttr(dnsZone, "nameservers.#", "2"),
				resource.TestCheckResourceAttr(dnsZone, "ds_records.#", "0"),
				func(*terraform.State) error { firstID = f.zoneID(t); return nil },
			),
		},
		resource.TestStep{
			ResourceName: dnsZone, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: importID(dnsZone, "id", "project_id"),
		},
		// not active: a warning, and the change stays planned
		resource.TestStep{
			Config:             zoneConfig("dnssec = true"),
			ExpectNonEmptyPlan: true,
			Check:              resource.TestCheckResourceAttr(dnsZone, "ds_records.#", "0"),
		},
		resource.TestStep{
			PreConfig:        f.change(func() { f.onlyZone(t)["status"] = "active" }),
			Config:           zoneConfig("dnssec = true"),
			ConfigPlanChecks: planned(dnsZone, plancheck.ResourceActionUpdate),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(dnsZone, "dnssec", "true"),
				resource.TestCheckResourceAttr(dnsZone, "ds_records.0", "4711 13 2 abcdef"),
			),
		},
		resource.TestStep{
			PreConfig: f.change(func() {
				f.fail = func(operation string) *fakeError {
					if operation == "disableDnssecForDomainZone" {
						return &fakeError{Code: "CONFLICT", Message: "A DS record for example.com is still published"}
					}
					return nil
				}
			}),
			Config:      zoneConfig(""),
			ExpectError: regexp.MustCompile("still published"),
		},
		resource.TestStep{
			PreConfig: f.change(func() { f.fail = nil }),
			Config:    zoneConfig(""),
			Check: func(*terraform.State) error {
				if f.zoneID(t) != firstID {
					return fmt.Errorf("the zone was replaced")
				}
				return nil
			},
		},
		// deleted outside of Terraform
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.zones) }),
			Config:           zoneConfig(""),
			ConfigPlanChecks: planned(dnsZone, plancheck.ResourceActionCreate),
		},
	)
}

// A new zone with DNSSEC must not be marked for replacement.
func TestDNSZoneCreatedWithDNSSEC(t *testing.T) {
	f := newFakeAPI(t)
	runTerraform(t, f, f.dnsGone,
		resource.TestStep{Config: zoneConfig("dnssec = true"), ExpectNonEmptyPlan: true},
		resource.TestStep{
			PreConfig:        f.change(func() { f.onlyZone(t)["status"] = "active" }),
			Config:           zoneConfig("dnssec = true"),
			ConfigPlanChecks: planned(dnsZone, plancheck.ResourceActionUpdate),
			Check:            resource.TestCheckResourceAttr(dnsZone, "ds_records.#", "2"),
		},
	)
	if n := len(f.called("createDomainZone")); n != 1 {
		t.Errorf("created %d zones, want 1", n)
	}
}

func TestDNSZoneDomain(t *testing.T) {
	f := newFakeAPI(t)
	for _, domain := range []string{"Example.com", "example.com.", "example"} {
		runTerraform(t, f, nil, resource.TestStep{
			Config:      strings.Replace(zoneConfig(""), "example.com", domain, 1),
			ExpectError: regexp.MustCompile("must be a domain in lower case"),
		})
	}
}

func TestDNSRecord(t *testing.T) {
	f := newFakeAPI(t)
	runTerraform(t, f, f.dnsGone,
		resource.TestStep{
			Config: recordConfig("www.example.com", "A", "", "192.0.2.1", "192.0.2.2"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(dnsRecord, "ttl", "300"),
				resource.TestCheckResourceAttr(dnsRecord, "fqdn", "www.example.com"),
				func(*terraform.State) error {
					if name := f.records[f.zoneID(t)][0]["name"]; name != "www" {
						return fmt.Errorf("the API got the name %v, want www", name)
					}
					return nil
				},
			),
		},
		resource.TestStep{
			ResourceName: dnsRecord, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: importID(dnsRecord, "zone_id", "name", "type", "project_id"),
		},
		// another form of the same name, other values and TTL
		resource.TestStep{
			Config:           recordConfig("WWW.example.com.", "A", "ttl = 60", "192.0.2.3"),
			ConfigPlanChecks: planned(dnsRecord, plancheck.ResourceActionUpdate),
		},
		// changed in the console
		resource.TestStep{
			PreConfig: f.change(func() {
				f.records[f.zoneID(t)][0]["records"] = []any{"192.0.2.9"}
			}),
			Config:           recordConfig("www.example.com", "A", "ttl = 60", "192.0.2.3"),
			ConfigPlanChecks: planned(dnsRecord, plancheck.ResourceActionUpdate),
			Check: func(*terraform.State) error {
				if got := fmt.Sprint(f.records[f.zoneID(t)][0]["records"]); got != "[192.0.2.3]" {
					return fmt.Errorf("records are %s", got)
				}
				return nil
			},
		},
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.records) }),
			Config:           recordConfig("www.example.com", "A", "ttl = 60", "192.0.2.3"),
			ConfigPlanChecks: planned(dnsRecord, plancheck.ResourceActionCreate),
		},
		resource.TestStep{
			Config:           recordConfig("web", "A", "", "192.0.2.3"),
			ConfigPlanChecks: planned(dnsRecord, plancheck.ResourceActionReplace),
			Check:            resource.TestCheckResourceAttr(dnsRecord, "fqdn", "web.example.com"),
		},
	)
}

// Each step also checks that the plan after the apply is empty.
func TestDNSRecordForms(t *testing.T) {
	long := strings.Repeat("k", 300)
	for name, test := range map[string]struct {
		name, recordType string
		values           []string
		sent             string
	}{
		"apex":    {"@", "AAAA", []string{"2001:DB8:0::1"}, `[2001:db8::1]`},
		"cname":   {"www", "CNAME", []string{"Example.org"}, `[example.org.]`},
		"mx":      {"example.com", "MX", []string{"20 b.example.com.", "10 a.example.com"}, `[10 a.example.com. 20 b.example.com.]`},
		"srv":     {"_sip._tcp", "SRV", []string{"10 5 5060 sip.example.com"}, `[10 5 5060 sip.example.com.]`},
		"txt":     {"@", "TXT", []string{"v=spf1 -all", `"quoted"`}, `[quoted v=spf1 -all]`},
		"longtxt": {"dkim._domainkey", "TXT", []string{long}, fmt.Sprintf(`["%s" "%s"]`, long[:255], long[255:])},
		"caa":     {"@", "CAA", []string{`0 issue "ca.example.com"`}, `[0 issue "ca.example.com"]`},
		"star":    {"*.example.com", "A", []string{"192.0.2.1"}, `[192.0.2.1]`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			runTerraform(t, f, f.dnsGone, resource.TestStep{Config: recordConfig(test.name, test.recordType, "", test.values...)})
			if got := fmt.Sprint(f.called("upsertDomainZoneRRset")[0]["records"]); got != test.sent {
				t.Errorf("sent %s, want %s", got, test.sent)
			}
		})
	}
}

func TestDNSRecordRefused(t *testing.T) {
	for name, test := range map[string]struct {
		config, wanted string
		there          object
	}{
		"overwrite": {recordConfig("www", "A", "", "192.0.2.1"), `terraform import ADDRESS`, object{"name": "www", "type": "A", "ttl": 300, "records": []any{"192.0.2.9"}}},
		"cname":     {recordConfig("www", "CNAME", "", "a.example"), `can not stand beside`, object{"name": "www", "type": "A", "ttl": 300, "records": []any{"192.0.2.9"}}},
		"apex":      {recordConfig("@", "NS", "", "a.example"), `manages the\s+nameservers`, nil},
		"outside":   {recordConfig("www.example.org.", "A", "", "192.0.2.1"), `is not in the\s+zone`, nil},
		"address":   {recordConfig("www", "A", "", "2001:db8::1"), `is no address`, nil},
		"mx":        {recordConfig("www", "MX", "", "mail.example.com"), `does not have the form`, nil},
		"target":    {recordConfig("www", "CNAME", "", "web"), `full\s+name`, nil},
		"twice":     {recordConfig("www", "AAAA", "", "2001:db8::1", "2001:db8:0::1"), `given twice`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			runTerraform(t, f, nil,
				resource.TestStep{Config: zoneConfig("")},
				resource.TestStep{
					PreConfig: f.change(func() {
						if test.there != nil {
							f.records[f.zoneID(t)] = []object{test.there}
						}
					}),
					Config:      test.config,
					ExpectError: regexp.MustCompile(test.wanted),
				},
				// destroying needs a valid configuration again
				resource.TestStep{Config: zoneConfig("")},
			)
			if n := len(f.called("upsertDomainZoneRRset")); n != 0 {
				t.Errorf("wrote %d times", n)
			}
		})
	}
}

// The platform fills names under a wildcard, those records give way.
func TestDNSRecordOverWildcardFiller(t *testing.T) {
	f := newFakeAPI(t)
	runTerraform(t, f, nil,
		resource.TestStep{Config: zoneConfig("")},
		resource.TestStep{
			PreConfig: f.change(func() {
				f.records[f.zoneID(t)] = []object{
					{"name": "*.apps", "type": "A", "ttl": 300, "records": []any{"192.0.2.9"}},
					{"name": "a.apps", "type": "CNAME", "ttl": 300, "records": []any{"apps.example.com"}},
				}
			}),
			Config: recordConfig("a.apps", "A", "", "192.0.2.1"),
		},
	)
}

func TestTXTContent(t *testing.T) {
	for _, content := range []string{"", "a", `a "b" c`, `back\slash`, "ümlaut", " space ", strings.Repeat("x", 600), "tab\there"} {
		got, err := txtContent(txtRecord(content))
		if err != nil || got != content {
			t.Errorf("%q came back as %q, %v", content, got, err)
		}
	}
	for _, broken := range []string{`"a" b "c"`, `"a\"`} {
		if _, err := txtContent(broken); err == nil {
			t.Errorf("%s was accepted", broken)
		}
	}
}
