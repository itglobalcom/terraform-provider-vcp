package server_network_attachment

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// vcp_server_network_attachment driven against the fake. These tests live in
// the package itself: resource_test.go imports acctest, which imports the
// provider and through it this package, so its package cannot reach the model.

const (
	testServer  = "srv-1"
	testNetwork = "net-1"
)

func addresses(values ...string) types.List {
	elements := make([]attr.Value, len(values))
	for i, v := range values {
		elements[i] = types.StringValue(v)
	}
	return types.ListValueMust(types.StringType, elements)
}

// stateWith is the state of an interface NIC 12 holding the addresses.
func stateWith(values ...string) attachmentModel {
	return attachmentModel{
		ID:          types.Int64Value(12),
		ServerID:    types.StringValue(testServer),
		NetworkID:   types.StringValue(testNetwork),
		IPAddress:   types.StringValue(values[0]),
		IPAddresses: addresses(values...),
		MAC:         types.StringValue("aa:bb:cc:dd:ee:ff"),
		Mask:        types.Int64Value(24),
	}
}

// configWith is a configuration naming only ip_addresses.
func configWith(list types.List) attachmentModel {
	return attachmentModel{
		ID: types.Int64Null(), ServerID: types.StringValue(testServer), NetworkID: types.StringValue(testNetwork),
		IPAddress: types.StringNull(), IPAddresses: list, MAC: types.StringNull(), Mask: types.Int64Null(),
	}
}

// withLocations answers the server card and the location list. The server is
// in dc-2; dc-1 is listed first with the opposite answer, so a lookup that
// does not match the location of the server takes the wrong one.
func withLocations(api *fakeAPI, multipleIPs bool) {
	api.onJSON("GET servers/"+testServer, map[string]any{"server": map[string]any{
		"id": testServer, "location_id": "dc-2", "state": "Active",
	}})
	api.onJSON("GET locations", map[string]any{"locations": []map[string]any{
		{"id": "dc-1", "multiple_ips": !multipleIPs, "max_ipv4_per_nic": 8},
		{"id": "dc-2", "multiple_ips": multipleIPs, "max_ipv4_per_nic": 8},
	}})
}

func nicJSON(id int, addressList ...string) map[string]any {
	nic := map[string]any{
		"id": id, "server_id": testServer, "network_id": testNetwork,
		"mac": "aa:bb:cc:dd:ee:ff", "mask": 24,
	}
	if len(addressList) > 0 {
		nic["ip_address"] = addressList[0]
		nic["ip_addresses"] = addressList
	}
	return nic
}

func hasAttributeError(diags diag.Diagnostics, p path.Path, summary string) bool {
	for _, d := range diags.Errors() {
		withPath, ok := d.(diag.DiagnosticWithPath)
		if ok && withPath.Path().Equal(p) && d.Summary() == summary {
			return true
		}
	}
	return false
}

// TestValidateConfig_IPAddressConflictsWithIPAddresses: the API takes the
// addresses of an interface in one field, so a configuration naming both must
// fail at validate, not mid-apply; a value not known yet counts as set.
func TestValidateConfig_IPAddressConflictsWithIPAddresses(t *testing.T) {
	s := resourceSchema(t)
	cases := []struct {
		name     string
		address  types.String
		list     types.List
		conflict bool
	}{
		{"both set", types.StringValue("10.0.0.5"), addresses("10.0.0.5", "10.0.0.6"), true},
		{"ip_addresses not known yet", types.StringValue("10.0.0.5"), types.ListUnknown(types.StringType), true},
		{"ip_addresses alone", types.StringNull(), addresses("10.0.0.5", "10.0.0.6"), false},
		{"ip_address alone", types.StringValue("10.0.0.5"), types.ListNull(types.StringType), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			config := configWith(c.list)
			config.IPAddress = c.address
			resp := resource.ValidateConfigResponse{}
			configuredResource(t, nil).ValidateConfig(context.Background(),
				resource.ValidateConfigRequest{Config: configOf(t, s, config)}, &resp)

			if got := hasAttributeError(resp.Diagnostics, path.Root("ip_address"), "Conflicting Attributes"); got != c.conflict {
				t.Errorf("conflict on ip_address = %v, want %v (diags: %v)", got, c.conflict, resp.Diagnostics)
			}
			if !c.conflict && resp.Diagnostics.HasError() {
				t.Errorf("unexpected errors: %v", resp.Diagnostics)
			}
		})
	}
}

// modifyPlan runs ModifyPlan for an update from state to config, the plan
// being the configuration over the state as the attribute modifiers leave it.
func modifyPlan(t *testing.T, api *fakeAPI, state, config attachmentModel) resource.ModifyPlanResponse {
	t.Helper()
	s := resourceSchema(t)
	plan := state
	plan.IPAddresses = config.IPAddresses
	if !config.ServerID.IsNull() {
		plan.ServerID = config.ServerID
	}
	if !config.NetworkID.IsNull() {
		plan.NetworkID = config.NetworkID
	}
	req := resource.ModifyPlanRequest{
		Config: configOf(t, s, config),
		Plan:   planOf(t, s, plan),
		State:  stateOf(t, s, state),
	}
	resp := resource.ModifyPlanResponse{Plan: req.Plan}
	configuredResource(t, api).ModifyPlan(context.Background(), req, &resp)
	return resp
}

// TestModifyPlan_IPAddressesInPlaceOrReplace: a change of the addresses is
// applied in place only where the location of the server reports
// multiple_ips; elsewhere the API refuses it, so the plan must replace.
func TestModifyPlan_IPAddressesInPlaceOrReplace(t *testing.T) {
	t.Run("multiple_ips — in place, ip_address follows the first address", func(t *testing.T) {
		api := newFakeAPI(t)
		withLocations(api, true)

		resp := modifyPlan(t, api, stateWith("10.0.0.5"), configWith(addresses("10.0.0.7", "10.0.0.8")))
		if resp.Diagnostics.HasError() {
			t.Fatalf("ModifyPlan failed: %v", resp.Diagnostics)
		}
		if len(resp.RequiresReplace) != 0 {
			t.Errorf("RequiresReplace = %v, want none", resp.RequiresReplace)
		}
		var planned types.String
		resp.Plan.GetAttribute(context.Background(), path.Root("ip_address"), &planned)
		if !planned.Equal(types.StringValue("10.0.0.7")) {
			t.Errorf("planned ip_address = %v, want the first planned address 10.0.0.7", planned)
		}
		if api.count("GET servers/"+testServer) != 1 || api.count("GET locations") != 1 {
			t.Errorf("the location of the server was not read: %v", api.calls())
		}
	})

	t.Run("no multiple_ips — replaces the interface", func(t *testing.T) {
		api := newFakeAPI(t)
		withLocations(api, false)

		resp := modifyPlan(t, api, stateWith("10.0.0.5"), configWith(addresses("10.0.0.7", "10.0.0.8")))
		if resp.Diagnostics.HasError() {
			t.Fatalf("ModifyPlan failed: %v", resp.Diagnostics)
		}
		if !reflect.DeepEqual(resp.RequiresReplace, path.Paths{path.Root("ip_addresses")}) {
			t.Errorf("RequiresReplace = %v, want [ip_addresses]", resp.RequiresReplace)
		}
	})

	// A first element null (an unset variable in the list) is not an address
	// yet: ip_address must stay unknown, a null would promise an interface
	// without its first address and the apply would fail as inconsistent.
	t.Run("multiple_ips — first address null, ip_address unknown", func(t *testing.T) {
		api := newFakeAPI(t)
		withLocations(api, true)

		list := types.ListValueMust(types.StringType, []attr.Value{types.StringNull(), types.StringValue("10.0.0.8")})
		resp := modifyPlan(t, api, stateWith("10.0.0.5"), configWith(list))
		if resp.Diagnostics.HasError() {
			t.Fatalf("ModifyPlan failed: %v", resp.Diagnostics)
		}
		var planned types.String
		resp.Plan.GetAttribute(context.Background(), path.Root("ip_address"), &planned)
		if !planned.IsUnknown() {
			t.Errorf("planned ip_address = %v, want unknown", planned)
		}
	})

	t.Run("location of the server not listed — the plan fails", func(t *testing.T) {
		api := newFakeAPI(t)
		withLocations(api, true)
		api.onJSON("GET locations", map[string]any{"locations": []map[string]any{{"id": "dc-1", "multiple_ips": true}}})

		resp := modifyPlan(t, api, stateWith("10.0.0.5"), configWith(addresses("10.0.0.7")))
		if !resp.Diagnostics.HasError() || resp.Diagnostics.Errors()[0].Summary() != "Error Reading Server Location" {
			t.Errorf("diags = %v, want Error Reading Server Location", resp.Diagnostics)
		}
	})

	// Nothing to decide: no call to the API, no replacement from here.
	for _, c := range []struct {
		name          string
		state, config attachmentModel
	}{
		{"ip_addresses not configured", stateWith("10.0.0.5"), configWith(types.ListNull(types.StringType))},
		{"addresses unchanged", stateWith("10.0.0.5", "10.0.0.6"), configWith(addresses("10.0.0.5", "10.0.0.6"))},
		{"new network replaces anyway", stateWith("10.0.0.5"), func() attachmentModel {
			m := configWith(addresses("10.0.0.7"))
			m.NetworkID = types.StringValue("net-2")
			return m
		}()},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := newFakeAPI(t)
			withLocations(api, false)

			resp := modifyPlan(t, api, c.state, c.config)
			if resp.Diagnostics.HasError() {
				t.Fatalf("ModifyPlan failed: %v", resp.Diagnostics)
			}
			if len(resp.RequiresReplace) != 0 {
				t.Errorf("RequiresReplace = %v, want none", resp.RequiresReplace)
			}
			if calls := api.calls(); len(calls) != 0 {
				t.Errorf("the API was asked %v, want nothing", calls)
			}
		})
	}

	t.Run("create — nothing to decide", func(t *testing.T) {
		api := newFakeAPI(t)
		s := resourceSchema(t)
		config := configWith(addresses("10.0.0.7"))
		req := resource.ModifyPlanRequest{Config: configOf(t, s, config), Plan: planOf(t, s, config), State: emptyState(s)}
		resp := resource.ModifyPlanResponse{Plan: req.Plan}
		configuredResource(t, api).ModifyPlan(context.Background(), req, &resp)
		if resp.Diagnostics.HasError() || len(resp.RequiresReplace) != 0 || len(api.calls()) != 0 {
			t.Errorf("create: diags %v, replace %v, calls %v — want none", resp.Diagnostics, resp.RequiresReplace, api.calls())
		}
	})
}

func update(t *testing.T, api *fakeAPI, state, plan attachmentModel) (attachmentModel, resource.UpdateResponse) {
	t.Helper()
	s := resourceSchema(t)
	req := resource.UpdateRequest{Plan: planOf(t, s, plan), State: stateOf(t, s, state)}
	resp := resource.UpdateResponse{State: stateOf(t, s, plan)}
	configuredResource(t, api).Update(context.Background(), req, &resp)
	var out attachmentModel
	if !resp.Diagnostics.HasError() {
		readModel(t, resp.State, &out)
	}
	return out, resp
}

// TestUpdate_IPAddresses: an in-place change sends only the addresses —
// bandwidth_mbps belongs to the shared public network and the API refuses it
// here — and records what the platform reports after the task.
func TestUpdate_IPAddresses(t *testing.T) {
	t.Run("changed — PUT of the addresses, state from the NIC", func(t *testing.T) {
		api := newFakeAPI(t)
		api.onJSON("PUT servers/srv-1/nics/12", map[string]any{"task_id": "l1t1"})
		api.onJSON("GET tasks/l1t1", task("l1t1", "Completed", nil))
		api.onJSON("GET servers/srv-1/nics/12", map[string]any{"nic": nicJSON(12, "10.0.0.7", "10.0.0.8")})

		plan := stateWith("10.0.0.7", "10.0.0.8")
		got, resp := update(t, api, stateWith("10.0.0.5"), plan)
		if resp.Diagnostics.HasError() {
			t.Fatalf("Update failed: %v", resp.Diagnostics)
		}
		body := api.bodyOf(t, "PUT servers/srv-1/nics/12")
		want := map[string]any{"ip_addresses": []any{"10.0.0.7", "10.0.0.8"}}
		if !reflect.DeepEqual(body, want) {
			t.Errorf("PUT body = %v, want %v", body, want)
		}
		if api.count("GET tasks/l1t1") == 0 {
			t.Error("the task was not awaited")
		}
		if !got.IPAddresses.Equal(addresses("10.0.0.7", "10.0.0.8")) || got.IPAddress.ValueString() != "10.0.0.7" || got.ID.ValueInt64() != 12 {
			t.Errorf("state = %+v, want NIC 12 with 10.0.0.7, 10.0.0.8", got)
		}
	})

	t.Run("unchanged — no PUT; an old platform's single address fills ip_addresses", func(t *testing.T) {
		api := newFakeAPI(t)
		nic := nicJSON(12)
		nic["ip_address"] = "10.0.0.5"
		api.onJSON("GET servers/srv-1/nics/12", map[string]any{"nic": nic})

		got, resp := update(t, api, stateWith("10.0.0.5"), stateWith("10.0.0.5"))
		if resp.Diagnostics.HasError() {
			t.Fatalf("Update failed: %v", resp.Diagnostics)
		}
		for _, c := range api.calls() {
			if c != "GET servers/srv-1/nics/12" {
				t.Errorf("unexpected call %q", c)
			}
		}
		if !got.IPAddresses.Equal(addresses("10.0.0.5")) {
			t.Errorf("ip_addresses = %v, want [10.0.0.5] from ip_address", got.IPAddresses)
		}
	})
}

// nicsAPI answers the NIC list of the server: before before the creation,
// before plus created after it; the creation task ends in taskState.
func nicsAPI(t *testing.T, taskState string, before []map[string]any, created ...map[string]any) *fakeAPI {
	t.Helper()
	api := newFakeAPI(t)
	posted := false
	api.on("GET servers/srv-1/nics", func([]byte) (int, any) {
		api.mu.Lock()
		defer api.mu.Unlock()
		list := append([]map[string]any{}, before...)
		if posted {
			list = append(list, created...)
		}
		return http.StatusOK, map[string]any{"nics": list}
	})
	api.on("POST servers/srv-1/nics", func([]byte) (int, any) {
		api.mu.Lock()
		defer api.mu.Unlock()
		posted = true
		return http.StatusOK, map[string]any{"task_id": "l1t1"}
	})
	api.onJSON("GET tasks/l1t1", task("l1t1", taskState, nil))
	api.onJSON("GET servers/srv-1", map[string]any{"server": map[string]any{"id": testServer, "location_id": "dc-2", "state": "Active"}})
	return api
}

func create(t *testing.T, api *fakeAPI, plan attachmentModel) resource.CreateResponse {
	t.Helper()
	s := resourceSchema(t)
	resp := resource.CreateResponse{State: emptyState(s)}
	configuredResource(t, api).Create(context.Background(), resource.CreateRequest{Plan: planOf(t, s, plan)}, &resp)
	return resp
}

// createPlan is the plan of a new interface with the given addresses; the
// computed values are unknown, as the framework hands them to Create.
func createPlan(list types.List) attachmentModel {
	return attachmentModel{
		ID: types.Int64Unknown(), ServerID: types.StringValue(testServer), NetworkID: types.StringValue(testNetwork),
		IPAddress: types.StringUnknown(), IPAddresses: list, MAC: types.StringUnknown(), Mask: types.Int64Unknown(),
	}
}

// TestCreate_IPAddresses: the addresses go to the API in ip_addresses beside
// network_id, and ip_address is not sent next to them.
func TestCreate_IPAddresses(t *testing.T) {
	old := nicJSON(11, "10.0.0.2")
	api := nicsAPI(t, "Completed", []map[string]any{old}, nicJSON(12, "10.0.0.7", "10.0.0.8"))

	resp := create(t, api, createPlan(addresses("10.0.0.7", "10.0.0.8")))
	if resp.Diagnostics.HasError() {
		t.Fatalf("Create failed: %v", resp.Diagnostics)
	}
	body := api.bodyOf(t, "POST servers/srv-1/nics")
	want := map[string]any{"network_id": testNetwork, "ip_addresses": []any{"10.0.0.7", "10.0.0.8"}}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("POST body = %v, want %v", body, want)
	}
	var got attachmentModel
	readModel(t, resp.State, &got)
	if got.ID.ValueInt64() != 12 || !got.IPAddresses.Equal(addresses("10.0.0.7", "10.0.0.8")) || got.IPAddress.ValueString() != "10.0.0.7" {
		t.Errorf("state = %+v, want NIC 12 with 10.0.0.7, 10.0.0.8", got)
	}
}

// TestCreate_WaitFailsRecordsNewNICByID: when the wait for a created NIC
// fails, the NIC is found by the id missing from the snapshot — not by network
// and address: the server already has an interface in the same network listed
// first, and the address was left to the platform. With two new NICs or none
// there is nothing certain to record, and recording the wrong NIC would hand it
// to the next apply to replace.
func TestCreate_WaitFailsRecordsNewNICByID(t *testing.T) {
	sameNetwork := nicJSON(11, "10.0.0.5")

	t.Run("one new NIC — recorded with a warning", func(t *testing.T) {
		api := nicsAPI(t, "Failed", []map[string]any{sameNetwork}, nicJSON(12, "10.0.0.6"))

		resp := create(t, api, createPlan(types.ListUnknown(types.StringType)))
		if !resp.Diagnostics.HasError() {
			t.Fatal("Create must report the failed wait")
		}
		if resp.Diagnostics.WarningsCount() != 1 || resp.Diagnostics.Warnings()[0].Summary() != "Attachment Recorded Despite Error" {
			t.Errorf("warnings = %v, want Attachment Recorded Despite Error", resp.Diagnostics.Warnings())
		}
		var got attachmentModel
		readModel(t, resp.State, &got)
		if got.ID.ValueInt64() != 12 {
			t.Errorf("recorded NIC %d, want the new NIC 12", got.ID.ValueInt64())
		}
	})

	for _, c := range []struct {
		name    string
		created []map[string]any
	}{
		{"two new NICs — none recorded", []map[string]any{nicJSON(12, "10.0.0.6"), nicJSON(13, "10.0.0.7")}},
		{"no new NIC — none recorded", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := nicsAPI(t, "Failed", []map[string]any{sameNetwork}, c.created...)

			resp := create(t, api, createPlan(types.ListUnknown(types.StringType)))
			if !resp.Diagnostics.HasError() {
				t.Fatal("Create must report the failed wait")
			}
			if !resp.State.Raw.IsNull() {
				t.Errorf("state recorded %v, want none", resp.State.Raw)
			}
		})
	}
}
