package server_network_attachment_test

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	server_attachment "github.com/itglobalcom/terraform-provider-vcp/internal/services/server_network_attachment"
)

// TestServerAttachmentSchema_ForceNewFields guards the replace semantics: the
// API recreates the NIC when the server, the network or the IP changes, so all
// three must carry RequiresReplace. Without it Terraform would call Update —
// which is a deliberate no-op here — and silently keep the old NIC while
// reporting the new config as applied.
func TestServerAttachmentSchema_ForceNewFields(t *testing.T) {
	var resp resource.SchemaResponse
	server_attachment.NewResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)

	for _, name := range []string{"server_id", "network_id", "ip_address"} {
		attr, ok := resp.Schema.Attributes[name]
		if !ok {
			t.Errorf("schema has no %q attribute", name)
			continue
		}
		sa, ok := attr.(schema.StringAttribute)
		if !ok {
			t.Errorf("%q is %T, expected schema.StringAttribute", name, attr)
			continue
		}
		if !hasRequiresReplace(sa) {
			t.Errorf("%q must have stringplanmodifier.RequiresReplace()", name)
		}
	}

	// Negative control: `mac` is purely computed (UseStateForUnknown only), so a
	// helper that reported RequiresReplace everywhere would be caught here.
	if mac, ok := resp.Schema.Attributes["mac"].(schema.StringAttribute); ok {
		if hasRequiresReplace(mac) {
			t.Error(`"mac" must NOT have RequiresReplace (the detector is matching everything)`)
		}
		if len(mac.PlanModifiers) == 0 {
			t.Error(`"mac" is expected to carry UseStateForUnknown; the negative control is vacuous`)
		}
	} else {
		t.Error(`schema has no "mac" string attribute for the negative control`)
	}
}

// hasRequiresReplace reports whether the attribute carries a RequiresReplace
// plan modifier, identified by its public description text.
func hasRequiresReplace(a schema.StringAttribute) bool {
	for _, pm := range a.PlanModifiers {
		if strings.Contains(pm.Description(context.Background()), "destroy and recreate the resource") {
			return true
		}
	}
	return false
}

func attachmentSchema(t *testing.T) schema.Schema {
	t.Helper()
	var resp resource.SchemaResponse
	server_attachment.NewResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	return resp.Schema
}

// TestServerAttachmentSchema_IPAddresses guards ip_addresses: settable and
// filled from the platform when not set, with no RequiresReplace of its own —
// whether a change replaces the interface depends on the location and is
// decided in ModifyPlan; a RequiresReplace here would replace it everywhere.
// The validators refuse at plan time what the API would refuse mid-apply or
// what would come back different from the configuration: an empty list, a
// repeated address, an empty one (the platform would fill it).
func TestServerAttachmentSchema_IPAddresses(t *testing.T) {
	list, ok := attachmentSchema(t).Attributes["ip_addresses"].(schema.ListAttribute)
	if !ok {
		t.Fatal(`"ip_addresses" must be a schema.ListAttribute: the first address is ip_address, so order matters`)
	}
	if !list.Optional || !list.Computed {
		t.Errorf("ip_addresses Optional=%v Computed=%v, want both", list.Optional, list.Computed)
	}
	if !list.ElementType.Equal(types.StringType) {
		t.Errorf("ip_addresses element type = %v, want String", list.ElementType)
	}
	for _, pm := range list.PlanModifiers {
		if strings.Contains(pm.Description(context.Background()), "destroy and recreate the resource") {
			t.Error("ip_addresses must not carry RequiresReplace: in place is decided per location in ModifyPlan")
		}
	}

	cases := []struct {
		name    string
		values  []string
		wantErr bool
	}{
		{"several addresses", []string{"10.0.0.5", "10.0.0.6"}, false},
		{"one address", []string{"10.0.0.5"}, false},
		{"empty list", []string{}, true},
		{"repeated address", []string{"10.0.0.5", "10.0.0.5"}, true},
		{"empty address", []string{"10.0.0.5", ""}, true},
	}
	for _, c := range cases {
		elements := make([]attr.Value, len(c.values))
		for i, v := range c.values {
			elements[i] = types.StringValue(v)
		}
		value := types.ListValueMust(types.StringType, elements)
		hasErr := false
		for _, v := range list.Validators {
			resp := &validator.ListResponse{}
			v.ValidateList(context.Background(), validator.ListRequest{Path: path.Root("ip_addresses"), ConfigValue: value}, resp)
			hasErr = hasErr || resp.Diagnostics.HasError()
		}
		if hasErr != c.wantErr {
			t.Errorf("%s: %v → error %v, want %v", c.name, c.values, hasErr, c.wantErr)
		}
	}
}

// TestServerAttachmentSchema_IPAddressKeptOnInPlaceChange runs the plan
// modifiers of ip_address in their order. An in-place change of ip_addresses
// leaves ip_address unknown in the plan; the state value must be taken before
// RequiresReplace looks, or that change would replace the interface. A new
// value of ip_address from the configuration still replaces it.
func TestServerAttachmentSchema_IPAddressKeptOnInPlaceChange(t *testing.T) {
	address, ok := attachmentSchema(t).Attributes["ip_address"].(schema.StringAttribute)
	if !ok {
		t.Fatal(`schema has no "ip_address" string attribute`)
	}
	// Any non-null object: the modifiers only ask whether the resource exists.
	existing := tftypes.NewValue(tftypes.Object{}, map[string]tftypes.Value{})
	run := func(config, plan types.String) (bool, types.String) {
		state := types.StringValue("10.0.0.5")
		replace := false
		for _, pm := range address.PlanModifiers {
			req := planmodifier.StringRequest{
				Path: path.Root("ip_address"), ConfigValue: config, PlanValue: plan, StateValue: state,
				State: tfsdk.State{Raw: existing}, Plan: tfsdk.Plan{Raw: existing},
			}
			resp := &planmodifier.StringResponse{PlanValue: plan}
			pm.PlanModifyString(context.Background(), req, resp)
			plan = resp.PlanValue
			replace = replace || resp.RequiresReplace
		}
		return replace, plan
	}

	if replace, plan := run(types.StringNull(), types.StringUnknown()); replace || !plan.Equal(types.StringValue("10.0.0.5")) {
		t.Errorf("in-place change of ip_addresses: replace=%v plan=%v, want no replace and the state address", replace, plan)
	}
	if replace, _ := run(types.StringValue("10.0.0.9"), types.StringValue("10.0.0.9")); !replace {
		t.Error("a new ip_address in the configuration must replace the interface")
	}
}
