// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

const testProject = "c935bdbd-b6d3-4617-aa62-05be1aa6b4a6"

type object = map[string]any

// fakeAPI answers the GraphQL operations of the provider from memory, in the
// way the WX-ONE API does.
type fakeAPI struct {
	URL string

	mu        sync.Mutex
	lastID    int
	calls     []fakeCall
	networks  map[string]object
	groups    map[string]object
	instances map[string]object
	keys      map[string]object
	floating  map[string]object
	attached  map[string]object
	zones     map[string]object
	records   map[string][]object
	balancers map[string]object
	volumes   map[string]object
	// volumesAt are the IDs of the instances by those of their volumes
	volumesAt map[string]string
	nics      map[string][]object
	sources   map[string][]object
	// fail returns the error to answer an operation with, nil for none
	fail func(operation string) *fakeError
}

type fakeCall struct {
	Operation string
	Variables object
}

// fakeError is a GraphQL error, or without a code a refusal that the API
// reports only in the code and err fields of the answer.
type fakeError struct {
	Code    string
	Message string
}

var errNotFound = &fakeError{Code: "NOT_FOUND", Message: "Not found"}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{
		networks:  map[string]object{},
		groups:    map[string]object{},
		instances: map[string]object{},
		keys:      map[string]object{},
		floating:  map[string]object{},
		attached:  map[string]object{},
		zones:     map[string]object{},
		records:   map[string][]object{},
		balancers: map[string]object{},
		volumes:   map[string]object{},
		volumesAt: map[string]string{},
		nics:      map[string][]object{},
		sources:   map[string][]object{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/challenge", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"salt":"s","challenge":"c","date":"d","rounds":2}`)
	})
	mux.HandleFunc("/login", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "test"})
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("/graphql", f.graphql)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	f.URL = server.URL
	return f
}

func (f *fakeAPI) graphql(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OperationName string `json:"operationName"`
		Variables     object `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeCall{req.OperationName, req.Variables})

	var answer any
	var failed *fakeError
	if f.fail != nil {
		failed = f.fail(req.OperationName)
	}
	if failed == nil {
		answer, failed = f.answer(req.OperationName, req.Variables)
	}

	field := req.OperationName
	switch field {
	case "assignSecurityGroup":
		field = "createSecurityGroupAssociation"
	case "detachSecurityGroup":
		field = "deleteSecurityGroupAssociation"
	}

	body := object{"data": object{field: answer}}
	if failed != nil && failed.Code == "" {
		body = object{"data": object{field: object{"code": 400, "err": failed.Message, "msg": nil}}}
	} else if failed != nil {
		body = object{
			"data":   object{field: nil},
			"errors": []object{{"message": failed.Message, "path": []string{field}, "extensions": object{"code": failed.Code}}},
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeAPI) newID() string {
	f.lastID++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", f.lastID)
}

func ok(msg any) (any, *fakeError) {
	return object{"code": 200, "err": nil, "msg": msg}, nil
}

func (f *fakeAPI) answer(operation string, v object) (any, *fakeError) {
	id, _ := v["id"].(string)

	switch operation {
	case "me":
		return object{"id": "u", "username": "test@example.com", "role": 1}, nil

	case "createNetwork":
		return f.createNetwork(v)
	case "getNetwork":
		if n := f.networks[id]; n != nil {
			return ok(n)
		}
		return nil, errNotFound
	case "updateNetwork":
		if n := f.networks[id]; n != nil {
			n["name"] = v["name"]
			return ok(n)
		}
		return nil, errNotFound
	case "addIPv6ToNetwork", "setNetworkIPv6Inbound", "setNetworkStrictSources":
		n := f.networks[v["networkId"].(string)]
		if n == nil {
			return nil, errNotFound
		}
		switch operation {
		case "addIPv6ToNetwork":
			for _, s := range n["subnets"].([]object) {
				if s["ipVersion"] == "IPv6" {
					return nil, &fakeError{Code: "CONFLICT", Message: "The network has IPv6 already"}
				}
			}
			f.addIPv6(n)
		case "setNetworkIPv6Inbound":
			n["ipv6Inbound"] = v["allow"]
		case "setNetworkStrictSources":
			n["strictSources"] = v["strict"]
		}
		return ok(n)
	case "deleteNetwork":
		delete(f.networks, id)
		return ok("Network successfully deleted")

	case "createSecurityGroup", "setSecurityGroup":
		if operation == "createSecurityGroup" {
			id = f.newID()
		} else if f.groups[id] == nil {
			return nil, errNotFound
		}
		// a new ID for each rule, in another order than they were sent
		var rules []object
		for _, r := range v["rules"].([]any) {
			rule := object{"id": f.newID()}
			for k, x := range r.(object) {
				rule[k] = x
			}
			rules = append(rules, rule)
		}
		slices.Reverse(rules)
		f.groups[id] = object{"id": id, "name": v["name"], "description": v["description"], "rules": rules}
		return ok(f.groups[id])
	case "deleteSecurityGroup":
		if f.groups[id] == nil {
			return nil, errNotFound
		}
		delete(f.groups, id)
		return ok("")
	case "assignSecurityGroup":
		return ok(object{"id": f.newID()})
	case "detachSecurityGroup":
		return ok("")

	case "createInstance":
		id = f.newID()
		var keys []object
		for _, k := range v["sshKeys"].([]any) {
			keys = append(keys, object{"id": k, "name": "key", "publicKey": "ssh-ed25519 x"})
		}
		f.instances[id] = object{
			"id": id, "name": v["name"], "status": "running",
			"availabilityZone": v["zone"], "flavorId": v["flavorId"],
			"properties": object{
				"networkId": v["networkId"],
				"image":     object{"id": v["imageId"], "name": "image"},
				"sshKeys":   keys,
			},
		}
		return ok(f.instances[id])
	case "getInstance":
		if i := f.instances[id]; i != nil {
			return ok(i)
		}
		return nil, errNotFound
	case "deleteInstance":
		if f.instances[id] == nil {
			return nil, errNotFound
		}
		delete(f.instances, id)
		return ok("")

	case "createKey":
		id = f.newID()
		f.keys[id] = object{"id": id, "name": v["name"], "publicKey": v["publicKey"], "projectWide": v["projectWide"], "projectId": v["projectId"]}
		return ok(f.keys[id])
	case "getKey":
		k := f.keys[id]
		if k == nil || k["projectWide"] == true && k["projectId"] != v["projectId"] {
			return nil, errNotFound
		}
		return ok(k)
	case "deleteKey":
		delete(f.keys, id)
		return ok("")

	case "createFloatingIP":
		id = f.newID()
		f.floating[id] = object{"id": id, "ip": "192.0.2.7"}
		return ok(f.floating[id])
	case "getFloatingIP":
		if ip := f.floating[id]; ip != nil {
			return ok(ip)
		}
		return object{"code": 200, "err": nil, "msg": nil}, nil
	case "deleteFloatingIP":
		delete(f.floating, id)
		return ok("")
	case "createFloatingGroup":
		vm := v["vms"].([]any)[0].(object)
		group := object{"id": f.newID(), "vmId": vm["vm"], "priority": vm["priority"]}
		f.attached[id] = object{
			"__typename":        "FloatingIPInstanceAttachment",
			"natToVmsPrivateIp": v["natToVmsPrivateIp"],
			"vms":               []object{group},
		}
		return ok([]object{group})
	case "getFloatingIPAttachment":
		if a := f.attached[id]; a != nil {
			return ok(a)
		}
		return object{"code": 200, "err": nil, "msg": nil}, nil
	case "deleteFloatingGroupByFloatingIpIdAndInstanceId":
		delete(f.attached, v["floatingIPId"].(string))
		return ok("")
	}

	if answer, failed, found := f.answerDNS(operation, v); found {
		return answer, failed
	}
	if answer, failed, found := f.answerLoadBalancer(operation, v); found {
		return answer, failed
	}
	if answer, failed, found := f.answerInstanceParts(operation, v); found {
		return answer, failed
	}
	return nil, &fakeError{Code: "BAD_REQUEST", Message: "unknown operation " + operation}
}

func (f *fakeAPI) createNetwork(v object) (any, *fakeError) {
	if v["ipv6Inbound"] == true && v["ipv6"] != true {
		return nil, &fakeError{Message: "Bad Request"}
	}
	id := f.newID()
	var subnets []object
	for _, s := range v["subnets"].([]any) {
		subnet := s.(object)
		subnets = append(subnets, object{"id": f.newID(), "name": subnet["name"], "ipVersion": subnet["ipVersion"], "cidr": subnet["cidr"]})
	}
	// the API promises no order
	slices.Reverse(subnets)
	f.networks[id] = object{
		"id": id, "name": v["name"], "availabilityZone": v["availabilityZone"], "subnets": subnets,
		"ipv6Inbound": v["ipv6Inbound"] == true, "strictSources": v["strictSources"] == true,
	}
	if v["ipv6"] == true {
		f.addIPv6(f.networks[id])
	}
	return ok(f.networks[id])
}

// addIPv6 gives the network the subnet the platform assigns, at the front.
func (f *fakeAPI) addIPv6(network object) {
	subnets := network["subnets"].([]object)
	network["subnets"] = append([]object{{
		"id": f.newID(), "name": "main-v6", "ipVersion": "IPv6", "cidr": "2001:db8:1::/64",
	}}, subnets...)
}

// change runs a function on the data of the API, as somebody in the console.
func (f *fakeAPI) change(do func()) func() {
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		do()
	}
}

// only returns the single entry of a map.
func only(t *testing.T, m map[string]object) object {
	t.Helper()
	if len(m) != 1 {
		t.Fatalf("expected one object, there are %d", len(m))
	}
	for _, v := range m {
		return v
	}
	return nil
}

// called returns the variables of each call of an operation.
func (f *fakeAPI) called(operation string) []object {
	f.mu.Lock()
	defer f.mu.Unlock()
	var found []object
	for _, c := range f.calls {
		if c.Operation == operation {
			found = append(found, c.Variables)
		}
	}
	return found
}

func (f *fakeAPI) providerConfig() string {
	return fmt.Sprintf(`
provider "wxone" {
  host     = %q
  username = "test@example.com"
  password = "test"
}
`, f.URL)
}

// runTerraform runs the steps with the installed terraform against the fake.
func runTerraform(t *testing.T, f *fakeAPI, check resource.TestCheckFunc, steps ...resource.TestStep) {
	t.Helper()
	bin, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform is not installed")
	}
	t.Setenv("TF_ACC_TERRAFORM_PATH", bin)
	t.Setenv("CHECKPOINT_DISABLE", "1")

	for i := range steps {
		if steps[i].Config != "" {
			steps[i].Config = f.providerConfig() + steps[i].Config
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"wxone": providerserver.NewProtocol6WithError(New("test")()),
		},
		CheckDestroy: check,
		Steps:        steps,
	})
}
