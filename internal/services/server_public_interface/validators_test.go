package server_public_interface

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// TestMultipleOf covers the custom bandwidth validator: the API only accepts
// multiples of 10, and null/unknown must be skipped (they are only knowable at
// apply time). Note that 0 passes here on purpose — it IS a multiple of 10; the
// lower bound is enforced by the int64validator.AtLeast(10) next to it in the
// schema.
func TestMultipleOf(t *testing.T) {
	v := multipleOf(10)

	cases := []struct {
		name    string
		value   types.Int64
		wantErr bool
	}{
		{"multiple", types.Int64Value(100), false},
		{"exactly the divisor", types.Int64Value(10), false},
		{"zero is a multiple", types.Int64Value(0), false},
		{"not a multiple", types.Int64Value(105), true},
		{"off by one", types.Int64Value(11), true},
		{"negative multiple", types.Int64Value(-20), false},
		{"negative non-multiple", types.Int64Value(-25), true},
		{"null is skipped", types.Int64Null(), false},
		{"unknown is skipped", types.Int64Unknown(), false},
	}

	for _, c := range cases {
		resp := &validator.Int64Response{}
		v.ValidateInt64(context.Background(), validator.Int64Request{
			Path:        path.Root("bandwidth_mbps"),
			ConfigValue: c.value,
		}, resp)

		if got := resp.Diagnostics.HasError(); got != c.wantErr {
			t.Errorf("%s: value %v → HasError()=%v, want %v (diags: %v)",
				c.name, c.value, got, c.wantErr, resp.Diagnostics)
		}
	}

	// The description is user-facing (shown in docs and errors).
	if d := v.Description(context.Background()); d != "value must be a multiple of 10" {
		t.Errorf("unexpected description: %q", d)
	}
}

// TestIPAddressCountAtLeastOne: an interface holds at least one address, so
// zero is refused at plan time instead of by the API mid-apply; null and
// unknown (not configured, or known only at apply) pass.
func TestIPAddressCountAtLeastOne(t *testing.T) {
	var resp resource.SchemaResponse
	NewResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	count, ok := resp.Schema.Attributes["ip_address_count"].(schema.Int64Attribute)
	if !ok {
		t.Fatal(`schema has no "ip_address_count" Int64 attribute`)
	}

	for _, c := range []struct {
		value   types.Int64
		wantErr bool
	}{
		{types.Int64Value(0), true},
		{types.Int64Value(-1), true},
		{types.Int64Value(1), false},
		{types.Int64Value(4), false},
		{types.Int64Null(), false},
		{types.Int64Unknown(), false},
	} {
		hasErr := false
		for _, v := range count.Validators {
			vr := &validator.Int64Response{}
			v.ValidateInt64(context.Background(), validator.Int64Request{Path: path.Root("ip_address_count"), ConfigValue: c.value}, vr)
			hasErr = hasErr || vr.Diagnostics.HasError()
		}
		if hasErr != c.wantErr {
			t.Errorf("ip_address_count %v → error %v, want %v", c.value, hasErr, c.wantErr)
		}
	}
}
