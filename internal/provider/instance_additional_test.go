package provider

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestAdditionalInput(t *testing.T) {
	userData := &userDataModel{Content: types.StringValue(`{"a":1}`), Mode: types.StringValue("deepmerge")}

	for name, c := range map[string]struct {
		in   *additionalModel
		want string
	}{
		"no block":          {nil, `null`},
		"empty block":       {&additionalModel{}, `{}`},
		"without sev_type":  {&additionalModel{UserData: userData}, `{"userData":{"content":{"a":1},"mode":"deepmerge"}}`},
		"unknown sev_type":  {&additionalModel{SevType: types.StringUnknown()}, `{}`},
		"with sev_type":     {&additionalModel{SevType: types.StringValue("sev_snp")}, `{"sevType":"sev_snp"}`},
		"user data no mode": {&additionalModel{UserData: &userDataModel{Content: types.StringValue(`{}`)}}, `{"userData":{"content":{}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(additionalInput(c.in))
			if err != nil {
				t.Fatal(err)
			}
			// what is null is as good as left out, an empty string is not
			var got any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if m, ok := got.(map[string]any); ok {
				dropNulls(m)
			}
			have, _ := json.Marshal(got)
			if string(have) != c.want {
				t.Errorf("got %s, want %s", have, c.want)
			}
		})
	}
}

func dropNulls(m map[string]any) {
	for k, v := range m {
		if v == nil {
			delete(m, k)
		} else if n, ok := v.(map[string]any); ok {
			dropNulls(n)
		}
	}
}

// The model has to read every attribute of the schema's additional block.
func TestAdditionalModelMatchesSchema(t *testing.T) {
	ctx := context.Background()
	var resp resource.SchemaResponse
	NewInstanceResource().Schema(ctx, resource.SchemaRequest{}, &resp)

	typ, ok := resp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	if !ok {
		t.Fatal("the schema is no object")
	}
	plan := tfsdk.Plan{Schema: resp.Schema, Raw: filled(t, typ)}

	var model instanceResourceModel
	if diags := plan.Get(ctx, &model); diags.HasError() {
		t.Fatal(diags)
	}
	if model.Additional == nil || model.Additional.SevOptions == nil ||
		model.Additional.SevOptions.DhCert.ValueString() != "x" ||
		model.Additional.SevOptions.KernelHashes.ValueString() != "x" {
		t.Errorf("sev_options were not read: %+v", model.Additional)
	}
}

// filled is a value of the type with "x" and true everywhere.
func filled(t *testing.T, typ tftypes.Type) tftypes.Value {
	t.Helper()
	switch v := typ.(type) {
	case tftypes.Object:
		vals := map[string]tftypes.Value{}
		for k, a := range v.AttributeTypes {
			vals[k] = filled(t, a)
		}
		return tftypes.NewValue(typ, vals)
	case tftypes.List:
		return tftypes.NewValue(typ, []tftypes.Value{filled(t, v.ElementType)})
	}
	if typ.Is(tftypes.Bool) {
		return tftypes.NewValue(typ, true)
	}
	return tftypes.NewValue(typ, "x")
}
