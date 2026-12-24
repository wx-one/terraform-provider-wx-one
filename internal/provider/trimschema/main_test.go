// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package main

import (
	"strings"
	"testing"

	"github.com/vektah/gqlparser/v2/ast"
)

// The repository is public, its schema holds only what the provider uses.
func TestRepositorySchema(t *testing.T) {
	if err := run("../genqlient.graphql", "../schema.graphql", nil); err != nil {
		t.Error(err)
	}
}

func TestTrim(t *testing.T) {
	trimmed, err := trim([]*ast.Source{{Name: "full", Input: `
"Zones"
enum AvailabilityZone { "Announced" wx_dus_1 "Not announced" wx_new }
type Used { id: ID! zone: AvailabilityZone internal: String }
type Other { id: ID! name: String }
union Any = Used | Other
type Unused { id: ID! }
input Filter { "All of it" name: String zone: AvailabilityZone }
type Query { "Gets it" get("By" filter: Filter): Any unused: Unused }
`}}, `query get($f: Filter) { get(filter: $f) { ... on Used { id zone } } }`)
	if err != nil {
		t.Fatal(err)
	}

	got := string(trimmed)
	for _, wanted := range []string{"wx_dus_1", "union Any = Used | Other", "type Other", "name: String"} {
		if !strings.Contains(got, wanted) {
			t.Errorf("%q is missing in\n%s", wanted, got)
		}
	}
	for _, unwanted := range []string{"wx_new", "nnounced", "internal", "nused", "All of it", "Gets it"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("%q is still in\n%s", unwanted, got)
		}
	}
}
