// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

// Command trimschema reduces a GraphQL schema to what the operations of the
// provider use. The schema in this repository holds only that, so run it when
// an operation needs something new:
//
//	go run ./internal/provider/trimschema -operations internal/provider/genqlient.graphql -out internal/provider/schema.graphql FULL_SCHEMA...
//
// and generate the client after it. Without a full schema it checks that the
// schema in the repository holds nothing else.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"slices"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/formatter"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// publicValues are the values of an enum that may be in the repository.
var publicValues = map[string][]string{
	"AvailabilityZone": {"wx_dus_1", "wx_dus_2", "wx_dus_3", "wx_dus"},
}

func main() {
	operations := flag.String("operations", "genqlient.graphql", "file with the operations")
	out := flag.String("out", "schema.graphql", "schema of the repository")
	flag.Parse()

	if err := run(*operations, *out, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(operations, out string, full []string) error {
	query, err := os.ReadFile(operations)
	if err != nil {
		return err
	}

	check := len(full) == 0
	if check {
		full = []string{out}
	}
	var sources []*ast.Source
	for _, name := range full {
		content, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		sources = append(sources, &ast.Source{Name: name, Input: string(content)})
	}

	trimmed, err := trim(sources, string(query))
	if err != nil {
		return err
	}
	if !check {
		return os.WriteFile(out, trimmed, 0o644)
	}
	if !bytes.Equal(trimmed, []byte(sources[0].Input)) {
		return fmt.Errorf("%s holds more than the operations use, run trimschema", out)
	}
	return nil
}

// trim returns the part of the schema that the operations use, without any
// description: those are written for others than the readers of this code.
func trim(sources []*ast.Source, query string) ([]byte, error) {
	schema, err := gqlparser.LoadSchema(sources...)
	if err != nil {
		return nil, err
	}
	document, errs := gqlparser.LoadQuery(schema, query)
	if len(errs) > 0 {
		return nil, errs
	}

	t := trimmer{schema: schema, fields: map[string]map[string]bool{}}
	for _, operation := range document.Operations {
		for _, variable := range operation.VariableDefinitions {
			t.use(variable.Type.Name())
		}
		t.selections(operation.SelectionSet)
	}
	for _, fragment := range document.Fragments {
		t.selections(fragment.SelectionSet)
	}

	result := &ast.SchemaDocument{}
	for name, fields := range t.fields {
		if definition := t.reduce(name, fields); definition != nil {
			result.Definitions = append(result.Definitions, definition)
		}
	}
	slices.SortFunc(result.Definitions, func(a, b *ast.Definition) int {
		if a.Name < b.Name {
			return -1
		}
		return 1
	})

	var buffer bytes.Buffer
	formatter.NewFormatter(&buffer, formatter.WithIndent("  ")).FormatSchemaDocument(result)

	// the operations have to be valid against what is left
	left, err := gqlparser.LoadSchema(&ast.Source{Name: "trimmed schema", Input: buffer.String()})
	if err != nil {
		return nil, err
	}
	if _, errs := gqlparser.LoadQuery(left, query); len(errs) > 0 {
		return nil, gqlerror.List(errs)
	}
	return buffer.Bytes(), nil
}

type trimmer struct {
	schema *ast.Schema
	// fields are the used fields of each used type
	fields map[string]map[string]bool
}

// use keeps a type. An input needs all its fields, whoever fills it has to
// know them.
func (t trimmer) use(name string) {
	if t.fields[name] != nil {
		return
	}
	t.fields[name] = map[string]bool{}

	switch definition := t.schema.Types[name]; definition.Kind {
	case ast.InputObject:
		for _, field := range definition.Fields {
			t.field(name, field)
		}
	case ast.Union:
		// the client fails on an answer of a type it does not know
		for _, member := range definition.Types {
			t.use(member)
		}
	}
}

func (t trimmer) field(parent string, field *ast.FieldDefinition) {
	t.use(parent)
	t.fields[parent][field.Name] = true
	t.use(field.Type.Name())
	for _, argument := range field.Arguments {
		t.use(argument.Type.Name())
	}
}

func (t trimmer) selections(set ast.SelectionSet) {
	for _, selection := range set {
		switch s := selection.(type) {
		case *ast.Field:
			if s.Name != "__typename" {
				t.field(s.ObjectDefinition.Name, s.Definition)
			}
			t.selections(s.SelectionSet)
		case *ast.InlineFragment:
			if s.TypeCondition != "" {
				t.use(s.TypeCondition)
			}
			t.selections(s.SelectionSet)
		case *ast.FragmentSpread:
			t.use(s.Definition.TypeCondition)
		}
	}
}

func (t trimmer) reduce(name string, fields map[string]bool) *ast.Definition {
	definition := *t.schema.Types[name]
	if definition.BuiltIn {
		return nil
	}
	definition.Description = ""

	var kept ast.FieldList
	for i, field := range definition.Fields {
		// a type needs a field, also if no operation asks for one
		if !fields[field.Name] && (len(fields) > 0 || i > 0) {
			continue
		}
		f := *field
		f.Description = ""
		f.Arguments = nil
		for _, argument := range field.Arguments {
			a := *argument
			a.Description = ""
			f.Arguments = append(f.Arguments, &a)
		}
		kept = append(kept, &f)
	}
	definition.Fields = kept

	var values ast.EnumValueList
	for _, value := range definition.EnumValues {
		if public, limited := publicValues[name]; !limited || slices.Contains(public, value.Name) {
			v := *value
			v.Description = ""
			values = append(values, &v)
		}
	}
	definition.EnumValues = values

	definition.Interfaces = slices.DeleteFunc(slices.Clone(definition.Interfaces), func(i string) bool {
		return t.fields[i] == nil
	})
	return &definition
}
