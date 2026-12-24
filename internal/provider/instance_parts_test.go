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
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// answerInstanceParts answers the operations on volumes, further networks,
// allowed sources and IPv6 floating IPs.
func (f *fakeAPI) answerInstanceParts(operation string, v object) (answer any, failed *fakeError, found bool) {
	reply := func(msg any) (any, *fakeError, bool) {
		answer, failed := ok(msg)
		return answer, failed, true
	}
	refuse := func(code, message string) (any, *fakeError, bool) {
		return nil, &fakeError{Code: code, Message: message}, true
	}
	id, _ := v["id"].(string)
	instance, _ := v["instanceId"].(string)
	volume := f.volumes[id]

	switch operation {
	case "createVolume":
		id = f.newID()
		f.volumes[id] = object{"id": id, "name": v["name"], "size": v["size"], "volumeType": v["volumeType"], "device": nil}
		return reply(f.volumes[id])
	case "getVolume", "extendVolume", "deleteVolume", "getVolumeAttachment", "attachVolumeToInstance", "detachVolumeFromInstance":
		if volume == nil {
			return nil, errNotFound, true
		}
	}

	switch operation {
	case "getVolume":
		// a new size arrives only after a while
		now := object{}
		for key, value := range volume {
			now[key] = value
		}
		if volume["grows"] != nil {
			volume["size"], volume["grows"] = volume["grows"], nil
		}
		delete(now, "grows")
		return reply(now)
	case "extendVolume":
		volume["grows"] = v["size"]
		return reply(volume)
	case "deleteVolume":
		if f.volumesAt[id] != "" {
			return refuse("BAD_REQUEST", "Volume is still attached to an Instance. Please detach it first")
		}
		delete(f.volumes, id)
		return reply("")
	case "getVolumeAttachment":
		if f.volumesAt[id] == "" {
			return reply(nil)
		}
		return reply(object{"id": f.volumesAt[id]})
	case "attachVolumeToInstance":
		f.volumesAt[id] = instance
		volume["device"] = v["device"]
		return reply("")
	case "detachVolumeFromInstance":
		if f.volumesAt[id] != instance {
			return nil, errNotFound, true
		}
		delete(f.volumesAt, id)
		return reply("")

	case "attachInstanceNetwork":
		nic := object{"id": f.newID(), "networkId": v["networkId"], "vlan": 100 + len(f.nics[instance]),
			"addresses": []string{"198.51.100.5"}, "guestConfig": "network: {}"}
		f.nics[instance] = append(f.nics[instance], nic)
		return reply(nic)
	case "getInstanceNetworks":
		return reply(f.nics[instance])
	case "detachInstanceNetwork":
		for at, nics := range f.nics {
			f.nics[at] = slices.DeleteFunc(nics, func(nic object) bool { return nic["id"] == id })
			if len(f.nics[at]) == 0 {
				delete(f.nics, at)
			}
		}
		return reply("")

	case "getInstanceAllowedSources":
		return reply(object{"nics": []object{
			{"nicId": f.newID(), "allowedSources": []object{{"cidr": "203.0.113.99/32"}}},
			{"nicId": nil, "allowedSources": f.sources[instance]},
		}})
	case "setInstanceAllowedSources":
		delete(f.sources, instance)
		for _, source := range v["allowedSources"].([]any) {
			prefix, _ := parseSource(source.(string))
			f.sources[instance] = append(f.sources[instance], object{"cidr": prefix.String()})
		}
		return reply(nil)

	case "allocateFloatingIPv6":
		id = f.newID()
		f.floating[id] = object{"id": id, "ip": "2001:db8::7"}
		return reply(f.floating[id])
	case "releaseFloatingIPv6":
		if f.attached[id] != nil {
			return refuse("CONFLICT", "Floating IPv6 is attached; detach it first.")
		}
		delete(f.floating, id)
		return reply("")
	case "attachFloatingIPv6":
		if f.attached[id] != nil {
			return refuse("CONFLICT", "Floating IPv6 is already attached.")
		}
		f.attached[id] = object{"__typename": "FloatingIPInstanceAttachment", "natToVmsPrivateIp": false,
			"vms": []object{{"id": f.newID(), "priority": 0, "vmId": instance}}}
		return reply(nil)
	case "detachFloatingIPv6":
		delete(f.attached, id)
		return reply("")
	}
	return nil, nil, false
}

func (f *fakeAPI) partsGone(*terraform.State) error {
	if n := len(f.volumes) + len(f.volumesAt) + len(f.nics) + len(f.sources) + len(f.floating) + len(f.attached); n > 0 {
		return fmt.Errorf("%d left behind", n)
	}
	return nil
}

// quickly makes the waits short.
func quickly(t *testing.T) {
	growth, update := volumeGrowth, instanceUpdate
	t.Cleanup(func() { volumeGrowth, instanceUpdate = growth, update })
	volumeGrowth = waitTimes{every: time.Millisecond, atMost: 200 * time.Millisecond}
	instanceUpdate = volumeGrowth
}

func volumeConfig(name string, size int, extra string) string {
	return fmt.Sprintf(`
resource "wxone_volume" "data" {
  project_id  = %q
  name        = %q
  size        = %d
  volume_type = "nvme_ssd"
}
`, testProject, name, size) + extra
}

func volumeAttachmentConfig(instance, device string) string {
	return fmt.Sprintf(`
resource "wxone_volume_attachment" "data" {
  project_id  = %q
  volume_id   = wxone_volume.data.id
  instance_id = %q
  device      = %q
}
`, testProject, instance, device)
}

func TestVolume(t *testing.T) {
	quickly(t)
	f := newFakeAPI(t)
	const address = "wxone_volume.data"
	runTerraform(t, f, f.partsGone,
		resource.TestStep{Config: volumeConfig("data", 100, "")},
		resource.TestStep{
			ResourceName: address, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: importID(address, "id", "project_id"),
		},
		resource.TestStep{
			Config:           volumeConfig("data", 200, ""),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionUpdate),
			Check: func(*terraform.State) error {
				if size := fmt.Sprint(only(t, f.volumes)["size"]); size != "200" {
					return fmt.Errorf("the volume has %s GB", size)
				}
				return nil
			},
		},
		resource.TestStep{Config: volumeConfig("data", 150, ""), ExpectError: regexp.MustCompile("can not shrink")},
		resource.TestStep{
			Config:           volumeConfig("other", 150, ""),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionReplace),
		},
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.volumes) }),
			Config:           volumeConfig("other", 150, ""),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionCreate),
		},
	)
}

// Without the new size in time the old one stays in the state.
func TestVolumeThatDoesNotGrow(t *testing.T) {
	quickly(t)
	f := newFakeAPI(t)
	runTerraform(t, f, f.partsGone,
		resource.TestStep{Config: volumeConfig("data", 100, "")},
		resource.TestStep{
			PreConfig: f.change(func() {
				f.fail = func(operation string) *fakeError {
					if operation == "getVolume" {
						only(t, f.volumes)["grows"] = nil
					}
					return nil
				}
			}),
			Config:      volumeConfig("data", 200, ""),
			ExpectError: regexp.MustCompile("Volume not extended yet"),
		},
		resource.TestStep{
			PreConfig:        f.change(func() { f.fail = nil }),
			Config:           volumeConfig("data", 200, ""),
			ConfigPlanChecks: planned("wxone_volume.data", plancheck.ResourceActionUpdate),
		},
	)
}

func TestVolumeAttachment(t *testing.T) {
	quickly(t)
	f := newFakeAPI(t)
	const address = "wxone_volume_attachment.data"
	busy := 0
	runTerraform(t, f, f.partsGone,
		resource.TestStep{
			// the instance is busy at first
			PreConfig: f.change(func() {
				f.fail = func(operation string) *fakeError {
					if operation == "attachVolumeToInstance" && busy < 3 {
						busy++
						return &fakeError{Code: "BAD_REQUEST", Message: "Instance is in updating state"}
					}
					return nil
				}
			}),
			Config: volumeConfig("data", 100, volumeAttachmentConfig(testVM1, "vdb")),
		},
		resource.TestStep{
			ResourceName: address, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: importID(address, "volume_id", "project_id"),
		},
		resource.TestStep{
			Config:           volumeConfig("data", 100, volumeAttachmentConfig(testVM2, "vdc")),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionReplace),
		},
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.volumesAt) }),
			Config:           volumeConfig("data", 100, volumeAttachmentConfig(testVM2, "vdc")),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionCreate),
		},
		// attached elsewhere in the console: not taken away from there
		resource.TestStep{
			PreConfig: f.change(func() {
				for id := range f.volumes {
					f.volumesAt[id] = testVM3
				}
			}),
			Config:      volumeConfig("data", 100, volumeAttachmentConfig(testVM2, "vdc")),
			ExpectError: regexp.MustCompile("is\\s+attached\\s+to\\s+the\\s+instance\\s+" + testVM3),
		},
		resource.TestStep{
			PreConfig: f.change(func() { clear(f.volumesAt) }),
			Config:    volumeConfig("data", 100, ""),
		},
	)
	if busy != 3 {
		t.Errorf("tried %d times while the instance was busy, want 3", busy)
	}
}

func TestInstanceNetwork(t *testing.T) {
	f := newFakeAPI(t)
	const address = "wxone_instance_network.backend"
	config := func(network string) string {
		return fmt.Sprintf(`
resource "wxone_instance_network" "backend" {
  project_id  = %q
  instance_id = %q
  network_id  = %q
}
`, testProject, testVM1, network)
	}
	runTerraform(t, f, f.partsGone,
		resource.TestStep{
			Config: config(testVIP),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr(address, "vlan", "100"),
				resource.TestCheckResourceAttr(address, "addresses.0", "198.51.100.5"),
				resource.TestCheckResourceAttr(address, "guest_config", "network: {}"),
			),
		},
		resource.TestStep{
			ResourceName: address, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: importID(address, "id", "instance_id", "project_id"),
		},
		resource.TestStep{
			Config:           config(testVM3),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionReplace),
		},
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.nics) }),
			Config:           config(testVM3),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionCreate),
		},
	)
}

func allowedSourcesConfig(sources ...string) string {
	return fmt.Sprintf(`
resource "wxone_instance_allowed_sources" "web" {
  project_id      = %q
  instance_id     = %q
  allowed_sources = [%s]
}
`, testProject, testVM1, `"`+strings.Join(sources, `", "`)+`"`)
}

func TestInstanceAllowedSources(t *testing.T) {
	f := newFakeAPI(t)
	const address = "wxone_instance_allowed_sources.web"
	runTerraform(t, f, f.partsGone,
		// an address without a prefix and another form of IPv6
		resource.TestStep{Config: allowedSourcesConfig("192.0.2.5", "2001:DB8:0::/64")},
		resource.TestStep{
			Config:           allowedSourcesConfig("192.0.2.5/32", "198.51.100.0/24"),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionUpdate),
		},
		resource.TestStep{
			ResourceName: address, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: importID(address, "instance_id", "project_id"),
		},
		// changed in the console
		resource.TestStep{
			PreConfig:        f.change(func() { f.sources[testVM1] = []object{{"cidr": "192.0.2.9/32"}} }),
			Config:           allowedSourcesConfig("192.0.2.5"),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionUpdate),
		},
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.sources) }),
			Config:           allowedSourcesConfig("192.0.2.5"),
			ConfigPlanChecks: planned(address, plancheck.ResourceActionCreate),
		},
	)
}

func TestInstanceAllowedSourcesRefused(t *testing.T) {
	f := newFakeAPI(t)
	f.sources[testVM1] = []object{{"cidr": "192.0.2.9/32"}}
	runTerraform(t, f, nil, resource.TestStep{
		Config:      allowedSourcesConfig("192.0.2.5"),
		ExpectError: regexp.MustCompile("terraform import ADDRESS"),
	})
	if n := len(f.called("setInstanceAllowedSources")); n != 0 {
		t.Errorf("overwrote the sources")
	}

	for source, wanted := range map[string]string{
		"192.0.2.5/24": "bits set behind",
		"0.0.0.0/0":    "every\\s+address",
		"web":          "no address",
	} {
		runTerraform(t, f, nil, resource.TestStep{Config: allowedSourcesConfig(source), ExpectError: regexp.MustCompile(wanted)})
	}
}

func TestFloatingIPv6(t *testing.T) {
	f := newFakeAPI(t)
	const ip, attachment = "wxone_floating_ipv6.web", "wxone_floating_ipv6_attachment.web"
	address := fmt.Sprintf("resource \"wxone_floating_ipv6\" \"web\" {\n  project_id = %q\n}\n", testProject)
	config := func(instance string) string {
		return address + fmt.Sprintf(`
resource "wxone_floating_ipv6_attachment" "web" {
  project_id       = %q
  floating_ipv6_id = wxone_floating_ipv6.web.id
  instance_id      = %q
}
`, testProject, instance)
	}
	runTerraform(t, f, f.partsGone,
		resource.TestStep{Config: config(testVM1), Check: resource.TestCheckResourceAttr(ip, "ip", "2001:db8::7")},
		resource.TestStep{
			ResourceName: ip, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: importID(ip, "id", "project_id"),
		},
		resource.TestStep{
			ResourceName: attachment, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: importID(attachment, "floating_ipv6_id", "project_id"),
		},
		resource.TestStep{
			Config:           config(testVM2),
			ConfigPlanChecks: planned(attachment, plancheck.ResourceActionReplace),
		},
		// attached elsewhere in the console: not taken away from there
		resource.TestStep{
			PreConfig:   f.change(func() { only(t, f.attached)["vms"].([]object)[0]["vmId"] = testVM3 }),
			Config:      config(testVM2),
			ExpectError: regexp.MustCompile("already\\s+attached"),
		},
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.attached) }),
			Config:           config(testVM2),
			ConfigPlanChecks: planned(attachment, plancheck.ResourceActionCreate),
		},
		resource.TestStep{
			PreConfig:        f.change(func() { clear(f.attached); clear(f.floating) }),
			Config:           config(testVM2),
			ConfigPlanChecks: planned(ip, plancheck.ResourceActionCreate),
		},
	)
}

func TestOnInstanceGivesUp(t *testing.T) {
	quickly(t)
	busy := errors.New("Instance is in updating state")
	if err := new(WxOneClients).onInstance(context.Background(), testVM1, func() error { return busy }); !errors.Is(err, busy) {
		t.Errorf("got %v, want the reason", err)
	}
}
