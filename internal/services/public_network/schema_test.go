package public_network

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// existing is any non-null object: the plan modifiers only ask whether the
// resource exists and is not being destroyed.
var existing = tftypes.NewValue(tftypes.Object{}, map[string]tftypes.Value{})

func networkSchema() schema.Schema {
	var resp resource.SchemaResponse
	NewResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	return resp.Schema
}

// TestPublicNetworkSchema_TagsIsSet: the API returns tags in its own order; as
// a List, apply would fail with "Provider produced inconsistent result after
// apply" — the regression vcp_network went through.
func TestPublicNetworkSchema_TagsIsSet(t *testing.T) {
	if _, ok := networkSchema().Attributes["tags"].(schema.SetAttribute); !ok {
		t.Fatalf(`"tags" must be schema.SetAttribute (order-insensitive), got %T`, networkSchema().Attributes["tags"])
	}
}

// runString applies the plan modifiers of a string attribute in their order
// to an update from state to config.
func runString(t *testing.T, name string, config, plan, state types.String) bool {
	t.Helper()
	a, ok := networkSchema().Attributes[name].(schema.StringAttribute)
	if !ok {
		t.Fatalf("schema has no %q string attribute", name)
	}
	replace := false
	for _, pm := range a.PlanModifiers {
		req := planmodifier.StringRequest{Path: path.Root(name), ConfigValue: config, PlanValue: plan, StateValue: state,
			State: tfsdk.State{Raw: existing}, Plan: tfsdk.Plan{Raw: existing}}
		resp := &planmodifier.StringResponse{PlanValue: plan}
		pm.PlanModifyString(context.Background(), req, resp)
		plan = resp.PlanValue
		replace = replace || resp.RequiresReplace
	}
	return replace
}

// runInt64 is runString for an Int64 attribute.
func runInt64(t *testing.T, name string, config, plan, state types.Int64) bool {
	t.Helper()
	a, ok := networkSchema().Attributes[name].(schema.Int64Attribute)
	if !ok {
		t.Fatalf("schema has no %q Int64 attribute", name)
	}
	replace := false
	for _, pm := range a.PlanModifiers {
		req := planmodifier.Int64Request{Path: path.Root(name), ConfigValue: config, PlanValue: plan, StateValue: state,
			State: tfsdk.State{Raw: existing}, Plan: tfsdk.Plan{Raw: existing}}
		resp := &planmodifier.Int64Response{PlanValue: plan}
		pm.PlanModifyInt64(context.Background(), req, resp)
		plan = resp.PlanValue
		replace = replace || resp.RequiresReplace
	}
	return replace
}

// TestPublicNetworkSchema_Replacement: the API has no update of a public
// network, so every argument but tags replaces it — without that, Update would
// record a change the platform never made.
func TestPublicNetworkSchema_Replacement(t *testing.T) {
	for _, name := range []string{"name", "location_id", "description"} {
		if !runString(t, name, types.StringValue("new"), types.StringValue("new"), types.StringValue("old")) {
			t.Errorf("a new %s must replace the network", name)
		}
	}
	if !runInt64(t, "prefix_length", types.Int64Value(28), types.Int64Value(28), types.Int64Value(29)) {
		t.Error("a new prefix_length must replace the network")
	}

	// A change of tags alone leaves the computed description unknown in the
	// plan; it must be taken from the state before RequiresReplace looks, or
	// editing a tag would return the network to the pool.
	if runString(t, "description", types.StringNull(), types.StringUnknown(), types.StringValue("issued")) {
		t.Error("a description not configured must not replace the network on a change of tags")
	}
}

// TestPublicNetworkSchema_ClusterTypeReplacement: the API does not report the
// cluster type, so the state of an imported network has none; naming it in the
// configuration then must not replace the network, and dropping it from the
// configuration neither. Only a change of a type both sides know replaces.
func TestPublicNetworkSchema_ClusterTypeReplacement(t *testing.T) {
	cases := []struct {
		name          string
		config, state types.Int64
		want          bool
	}{
		{"changed", types.Int64Value(2), types.Int64Value(1), true},
		{"named after import", types.Int64Value(2), types.Int64Null(), false},
		{"dropped from the configuration", types.Int64Null(), types.Int64Value(1), false},
		{"unchanged", types.Int64Value(1), types.Int64Value(1), false},
	}
	for _, c := range cases {
		if got := runInt64(t, "cluster_type_id", c.config, c.config, c.state); got != c.want {
			t.Errorf("%s: replace = %v, want %v", c.name, got, c.want)
		}
	}
}
