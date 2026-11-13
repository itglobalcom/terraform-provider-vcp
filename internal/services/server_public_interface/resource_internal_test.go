package server_public_interface

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// vcp_server_public_interface driven against the fake. These tests live in the
// package itself: resource_test.go imports acctest, which imports the provider
// and through it this package, so its package cannot reach the model.

const testServer = "srv-1"

func addresses(values ...string) types.List {
	elements := make([]attr.Value, len(values))
	for i, v := range values {
		elements[i] = types.StringValue(v)
	}
	return types.ListValueMust(types.StringType, elements)
}

// interfaceWith is the state of public NIC 12 with the bandwidth and addresses.
func interfaceWith(bandwidth int64, values ...string) publicInterfaceModel {
	return publicInterfaceModel{
		ID:             types.Int64Value(12),
		ServerID:       types.StringValue(testServer),
		BandwidthMbps:  types.Int64Value(bandwidth),
		IPAddressCount: types.Int64Value(int64(len(values))),
		IPAddress:      types.StringValue(values[0]),
		IPAddresses:    addresses(values...),
		MAC:            types.StringValue("aa:bb:cc:dd:ee:ff"),
		Mask:           types.Int64Value(24),
		Gateway:        types.StringValue("203.0.113.1"),
	}
}

func publicNIC(id, bandwidth int, values ...string) map[string]any {
	return map[string]any{
		"id": id, "server_id": testServer, "network_type": "PublicShared", "bandwidth_mbps": bandwidth,
		"ip_address": values[0], "ip_addresses": values, "mac": "aa:bb:cc:dd:ee:ff", "mask": 24, "gateway": "203.0.113.1",
	}
}

// TestModifyPlan_IPAddressCount: the platform picks the addresses it adds, so
// a new count leaves ip_addresses to the apply; kept from the state, the plan
// would promise the old list and the apply would fail as inconsistent.
func TestModifyPlan_IPAddressCount(t *testing.T) {
	s := resourceSchema(t)
	state := interfaceWith(50, "203.0.113.10")

	// Create and destroy have no state or no plan to compare: ModifyPlan must
	// leave them alone, reading the missing side would fail every create.
	t.Run("create and destroy — untouched", func(t *testing.T) {
		create := interfaceWith(50, "203.0.113.10")
		for name, req := range map[string]resource.ModifyPlanRequest{
			"create":  {Config: configOf(t, s, create), Plan: planOf(t, s, create), State: emptyState(s)},
			"destroy": {Config: tfsdk.Config{Schema: s, Raw: emptyState(s).Raw}, Plan: tfsdk.Plan{Schema: s, Raw: emptyState(s).Raw}, State: stateOf(t, s, state)},
		} {
			resp := resource.ModifyPlanResponse{Plan: req.Plan}
			configuredResource(t, nil).ModifyPlan(context.Background(), req, &resp)
			if resp.Diagnostics.HasError() || !resp.Plan.Raw.Equal(req.Plan.Raw) {
				t.Errorf("%s: diags %v, plan changed %v", name, resp.Diagnostics, !resp.Plan.Raw.Equal(req.Plan.Raw))
			}
		}
	})

	for _, c := range []struct {
		name        string
		count       int64
		wantUnknown bool
	}{
		{"count changed — addresses unknown", 3, true},
		{"count unchanged — addresses kept", 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan := state
			plan.IPAddressCount = types.Int64Value(c.count)
			req := resource.ModifyPlanRequest{Config: configOf(t, s, plan), Plan: planOf(t, s, plan), State: stateOf(t, s, state)}
			resp := resource.ModifyPlanResponse{Plan: req.Plan}
			configuredResource(t, nil).ModifyPlan(context.Background(), req, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("ModifyPlan failed: %v", resp.Diagnostics)
			}
			var planned types.List
			resp.Plan.GetAttribute(context.Background(), path.Root("ip_addresses"), &planned)
			if planned.IsUnknown() != c.wantUnknown {
				t.Errorf("planned ip_addresses = %v, unknown want %v", planned, c.wantUnknown)
			}
			if !c.wantUnknown && !planned.Equal(state.IPAddresses) {
				t.Errorf("planned ip_addresses = %v, want the state %v", planned, state.IPAddresses)
			}
		})
	}
}

// TestUpdate_BandwidthAndCount: a change of either is one PUT carrying only
// the changed fields, nothing changed is no call at all, and the state takes
// the number of addresses from the list the platform reports.
func TestUpdate_BandwidthAndCount(t *testing.T) {
	state := interfaceWith(50, "203.0.113.10")

	for _, c := range []struct {
		name      string
		bandwidth int64
		count     int64
		wantBody  map[string]any
	}{
		{"count only", 50, 3, map[string]any{"ip_address_count": float64(3)}},
		{"bandwidth only", 80, 1, map[string]any{"bandwidth_mbps": float64(80)}},
		{"both", 80, 3, map[string]any{"bandwidth_mbps": float64(80), "ip_address_count": float64(3)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := newFakeAPI(t)
			api.onJSON("PUT servers/srv-1/nics/12", map[string]any{"task_id": "l1t1"})
			api.onJSON("GET tasks/l1t1", task("l1t1", "Completed", nil))
			reported := []string{"203.0.113.10", "203.0.113.11", "203.0.113.12"}[:c.count]
			api.onJSON("GET servers/srv-1/nics/12", map[string]any{"nic": publicNIC(12, int(c.bandwidth), reported...)})

			plan := state
			plan.BandwidthMbps = types.Int64Value(c.bandwidth)
			plan.IPAddressCount = types.Int64Value(c.count)
			got, resp := update(t, api, state, plan)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Update failed: %v", resp.Diagnostics)
			}
			if body := api.bodyOf(t, "PUT servers/srv-1/nics/12"); !reflect.DeepEqual(body, c.wantBody) {
				t.Errorf("PUT body = %v, want %v", body, c.wantBody)
			}
			if got.IPAddressCount.ValueInt64() != c.count || !got.IPAddresses.Equal(addresses(reported...)) ||
				got.BandwidthMbps.ValueInt64() != c.bandwidth {
				t.Errorf("state = %+v, want bandwidth %d and %v", got, c.bandwidth, reported)
			}
		})
	}

	t.Run("nothing changed — no call, state kept", func(t *testing.T) {
		api := newFakeAPI(t)
		got, resp := update(t, api, state, state)
		if resp.Diagnostics.HasError() {
			t.Fatalf("Update failed: %v", resp.Diagnostics)
		}
		if calls := api.calls(); len(calls) != 0 {
			t.Errorf("the API was asked %v, want nothing", calls)
		}
		if !reflect.DeepEqual(got, state) {
			t.Errorf("state = %+v, want the prior %+v", got, state)
		}
	})
}

func update(t *testing.T, api *fakeAPI, state, plan publicInterfaceModel) (publicInterfaceModel, resource.UpdateResponse) {
	t.Helper()
	s := resourceSchema(t)
	req := resource.UpdateRequest{Plan: planOf(t, s, plan), State: stateOf(t, s, state)}
	resp := resource.UpdateResponse{State: stateOf(t, s, plan)}
	configuredResource(t, api).Update(context.Background(), req, &resp)
	var out publicInterfaceModel
	if !resp.Diagnostics.HasError() {
		readModel(t, resp.State, &out)
	}
	return out, resp
}

// TestCreate_IPAddressCount: the number of addresses goes to the API beside the
// bandwidth; not configured, it is left out and the API takes one.
func TestCreate_IPAddressCount(t *testing.T) {
	for _, c := range []struct {
		name     string
		count    types.Int64
		reported []string
		wantBody map[string]any
	}{
		{"count set", types.Int64Value(2), []string{"203.0.113.10", "203.0.113.11"},
			map[string]any{"bandwidth_mbps": float64(50), "ip_address_count": float64(2)}},
		{"count not set", types.Int64Unknown(), []string{"203.0.113.10"},
			map[string]any{"bandwidth_mbps": float64(50)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := newFakeAPI(t)
			posted := false
			api.on("GET servers/srv-1/nics", func([]byte) (int, any) {
				api.mu.Lock()
				defer api.mu.Unlock()
				if posted {
					return http.StatusOK, map[string]any{"nics": []any{publicNIC(12, 50, c.reported...)}}
				}
				return http.StatusOK, map[string]any{"nics": []any{}}
			})
			api.on("POST servers/srv-1/nics", func([]byte) (int, any) {
				api.mu.Lock()
				defer api.mu.Unlock()
				posted = true
				return http.StatusOK, map[string]any{"task_id": "l1t1"}
			})
			api.onJSON("GET tasks/l1t1", task("l1t1", "Completed", nil))
			api.onJSON("GET servers/srv-1", map[string]any{"server": map[string]any{"id": testServer, "state": "Active"}})

			s := resourceSchema(t)
			plan := publicInterfaceModel{
				ID: types.Int64Unknown(), ServerID: types.StringValue(testServer), BandwidthMbps: types.Int64Value(50),
				IPAddressCount: c.count, IPAddress: types.StringUnknown(), IPAddresses: types.ListUnknown(types.StringType),
				MAC: types.StringUnknown(), Mask: types.Int64Unknown(), Gateway: types.StringUnknown(),
			}
			resp := resource.CreateResponse{State: emptyState(s)}
			configuredResource(t, api).Create(context.Background(), resource.CreateRequest{Plan: planOf(t, s, plan)}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Create failed: %v", resp.Diagnostics)
			}
			if body := api.bodyOf(t, "POST servers/srv-1/nics"); !reflect.DeepEqual(body, c.wantBody) {
				t.Errorf("POST body = %v, want %v", body, c.wantBody)
			}
			var got publicInterfaceModel
			readModel(t, resp.State, &got)
			if got.IPAddressCount.ValueInt64() != int64(len(c.reported)) || !got.IPAddresses.Equal(addresses(c.reported...)) {
				t.Errorf("state count %v, addresses %v; want %d and %v", got.IPAddressCount, got.IPAddresses, len(c.reported), c.reported)
			}
		})
	}
}

// TestRead_OldPlatformAddress: a platform released before the interface could
// hold several addresses leaves ip_addresses out; the one address must still
// be the list and the count must be one, or the next plan would order a change
// of ip_address_count from 0.
func TestRead_OldPlatformAddress(t *testing.T) {
	api := newFakeAPI(t)
	nic := publicNIC(12, 50, "203.0.113.10")
	delete(nic, "ip_addresses")
	api.onJSON("GET servers/srv-1/nics/12", map[string]any{"nic": nic})

	s := resourceSchema(t)
	resp := resource.ReadResponse{State: stateOf(t, s, interfaceWith(50, "203.0.113.10"))}
	configuredResource(t, api).Read(context.Background(), resource.ReadRequest{State: resp.State}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Read failed: %v", resp.Diagnostics)
	}
	var got publicInterfaceModel
	readModel(t, resp.State, &got)
	if !got.IPAddresses.Equal(addresses("203.0.113.10")) || got.IPAddressCount.ValueInt64() != 1 {
		t.Errorf("ip_addresses %v, ip_address_count %v; want [203.0.113.10], 1", got.IPAddresses, got.IPAddressCount)
	}
}
