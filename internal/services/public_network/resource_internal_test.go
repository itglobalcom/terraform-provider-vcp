package public_network

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// vcp_public_network driven against the fake: issued from the pool by a task,
// tags by one call each, the cluster type kept from the configuration since the
// API does not report it, the network returned to the pool on destroy.

const networkID = "pn-1"

func tagSet(values ...string) types.Set {
	elements := make([]attr.Value, len(values))
	for i, v := range values {
		elements[i] = types.StringValue(v)
	}
	return types.SetValueMust(types.StringType, elements)
}

// networkJSON is the API answer for the network with the given tags.
func networkJSON(tags ...string) map[string]any {
	if tags == nil {
		tags = []string{}
	}
	return map[string]any{"public_network": map[string]any{
		"id": networkID, "location_id": "dc-1", "network_type": "PublicClient", "name": "web",
		"description": "front", "network_prefix": "203.0.113.8", "mask": 29, "prefix_length": 29,
		"gateway": "203.0.113.9", "server_ids": []string{"srv-1"}, "gateway_ids": []string{},
		"created": "2026-11-13", "tags": tags,
	}}
}

// networkState is the state of the network as Create leaves it.
func networkState(clusterType types.Int64, tags ...string) publicNetworkModel {
	return publicNetworkModel{
		ID: types.StringValue(networkID), Name: types.StringValue("web"), LocationID: types.StringValue("dc-1"),
		Description: types.StringValue("front"), PrefixLength: types.Int64Value(29), ClusterTypeID: clusterType,
		NetworkPrefix: types.StringValue("203.0.113.8"), Mask: types.Int64Value(29), Gateway: types.StringValue("203.0.113.9"),
		ServerIDs:  types.ListValueMust(types.StringType, []attr.Value{types.StringValue("srv-1")}),
		GatewayIDs: types.ListValueMust(types.StringType, []attr.Value{}), Created: types.StringValue("2026-11-13"),
		Tags: tagSet(tags...),
	}
}

// createPlan is the plan of a new network, computed values unknown.
func createPlan(clusterType types.Int64, tags ...string) publicNetworkModel {
	return publicNetworkModel{
		ID: types.StringUnknown(), Name: types.StringValue("web"), LocationID: types.StringValue("dc-1"),
		Description: types.StringValue("front"), PrefixLength: types.Int64Value(29), ClusterTypeID: clusterType,
		NetworkPrefix: types.StringUnknown(), Mask: types.Int64Unknown(), Gateway: types.StringUnknown(),
		ServerIDs: types.ListUnknown(types.StringType), GatewayIDs: types.ListUnknown(types.StringType),
		Created: types.StringUnknown(), Tags: tagSet(tags...),
	}
}

// issuingAPI answers the issue of the network; GET reports the tags added so far.
func issuingAPI(t *testing.T) *fakeAPI {
	t.Helper()
	api := newFakeAPI(t)
	var tags []string
	api.onJSON("POST networks/public", map[string]any{"task_id": "l1t1"})
	api.onJSON("GET tasks/l1t1", task("l1t1", "Completed", map[string]any{"network_id": networkID}))
	api.on("POST networks/public/pn-1/tags", func(body []byte) (int, any) {
		var tag struct {
			Value string `json:"value"`
		}
		_ = json.Unmarshal(body, &tag)
		api.mu.Lock()
		defer api.mu.Unlock()
		tags = append(tags, tag.Value)
		return http.StatusOK, nil
	})
	api.on("GET networks/public/pn-1", func([]byte) (int, any) {
		api.mu.Lock()
		defer api.mu.Unlock()
		return http.StatusOK, networkJSON(tags...)
	})
	return api
}

func create(t *testing.T, api *fakeAPI, plan publicNetworkModel) resource.CreateResponse {
	t.Helper()
	s := resourceSchema(t)
	resp := resource.CreateResponse{State: emptyState(s)}
	configuredResource(t, api).Create(context.Background(), resource.CreateRequest{Plan: planOf(t, s, plan)}, &resp)
	return resp
}

// TestCreate_IssuesFromThePool: the order carries the location, the prefix
// length, the name, the description and the cluster type when one is given;
// the tags are added after the issue; the state is what the platform reports,
// with the cluster type of the configuration.
func TestCreate_IssuesFromThePool(t *testing.T) {
	t.Run("cluster type and tags", func(t *testing.T) {
		api := issuingAPI(t)
		resp := create(t, api, createPlan(types.Int64Value(2), "a", "b"))
		if resp.Diagnostics.HasError() {
			t.Fatalf("Create failed: %v", resp.Diagnostics)
		}
		body := api.bodyOf(t, "POST networks/public")
		want := map[string]any{"location_id": "dc-1", "prefix_length": float64(29), "cluster_type_id": float64(2),
			"name": "web", "description": "front"}
		if !reflect.DeepEqual(body, want) {
			t.Errorf("POST body = %v, want %v", body, want)
		}
		if n := api.count("POST networks/public/pn-1/tags"); n != 2 {
			t.Errorf("%d tag calls, want one per tag", n)
		}
		var got publicNetworkModel
		readModel(t, resp.State, &got)
		if !reflect.DeepEqual(got, networkState(types.Int64Value(2), "a", "b")) {
			t.Errorf("state = %+v, want %+v", got, networkState(types.Int64Value(2), "a", "b"))
		}
	})

	t.Run("no cluster type — any type of the pool", func(t *testing.T) {
		api := issuingAPI(t)
		resp := create(t, api, createPlan(types.Int64Null()))
		if resp.Diagnostics.HasError() {
			t.Fatalf("Create failed: %v", resp.Diagnostics)
		}
		if _, sent := api.bodyOf(t, "POST networks/public")["cluster_type_id"]; sent {
			t.Error("cluster_type_id was sent although not configured")
		}
		var got publicNetworkModel
		readModel(t, resp.State, &got)
		if !got.ClusterTypeID.IsNull() {
			t.Errorf("cluster_type_id = %v, want null", got.ClusterTypeID)
		}
		// Without tags there is nothing to read back: the network from the
		// issue is the state, and a second read could only add a failure.
		if n := api.count("GET networks/public/pn-1"); n != 1 {
			t.Errorf("the network was read %d times, want once after the issue", n)
		}
	})

	// A failed tag must not lose the issued network from the state: the next
	// apply would issue another one and the first would stay paid for.
	t.Run("tag refused — the network stays in state", func(t *testing.T) {
		api := issuingAPI(t)
		api.on("POST networks/public/pn-1/tags", func([]byte) (int, any) {
			return http.StatusBadRequest, apiError(-1, "tag refused")
		})
		resp := create(t, api, createPlan(types.Int64Null(), "a"))
		if !resp.Diagnostics.HasError() {
			t.Fatal("the refused tag must be reported")
		}
		var got publicNetworkModel
		readModel(t, resp.State, &got)
		if got.ID.ValueString() != networkID {
			t.Errorf("state id = %v, want the issued %s", got.ID, networkID)
		}
	})
}

// TestRead: a network gone from the project leaves the state, so the next plan
// issues it again; a network present is refreshed and keeps the cluster type of
// the state, which the API does not report.
func TestRead(t *testing.T) {
	s := resourceSchema(t)

	t.Run("gone — removed from state", func(t *testing.T) {
		api := newFakeAPI(t)
		api.on("GET networks/public/pn-1", func([]byte) (int, any) { return http.StatusNotFound, nil })
		resp := resource.ReadResponse{State: stateOf(t, s, networkState(types.Int64Value(2)))}
		configuredResource(t, api).Read(context.Background(), resource.ReadRequest{State: resp.State}, &resp)
		if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
			t.Errorf("diags %v, state %v; want no error and no state", resp.Diagnostics, resp.State.Raw)
		}
	})

	t.Run("present — refreshed, cluster type kept", func(t *testing.T) {
		api := newFakeAPI(t)
		api.onJSON("GET networks/public/pn-1", networkJSON("ops"))
		prior := networkState(types.Int64Value(2))
		prior.Description = types.StringValue("stale")
		resp := resource.ReadResponse{State: stateOf(t, s, prior)}
		configuredResource(t, api).Read(context.Background(), resource.ReadRequest{State: resp.State}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("Read failed: %v", resp.Diagnostics)
		}
		var got publicNetworkModel
		readModel(t, resp.State, &got)
		if !reflect.DeepEqual(got, networkState(types.Int64Value(2), "ops")) {
			t.Errorf("state = %+v, want %+v", got, networkState(types.Int64Value(2), "ops"))
		}
	})
}

// TestUpdate_Tags: only the difference goes to the API — a tag kept is neither
// added nor removed — and the cluster type of the plan is recorded.
func TestUpdate_Tags(t *testing.T) {
	api := newFakeAPI(t)
	api.on("POST networks/public/pn-1/tags", func([]byte) (int, any) { return http.StatusOK, nil })
	api.on("DELETE networks/public/pn-1/tags/a", func([]byte) (int, any) { return http.StatusOK, nil })
	api.onJSON("GET networks/public/pn-1", networkJSON("b", "c"))

	s := resourceSchema(t)
	state := networkState(types.Int64Null(), "a", "b")
	plan := networkState(types.Int64Value(3), "b", "c")
	req := resource.UpdateRequest{Plan: planOf(t, s, plan), State: stateOf(t, s, state)}
	resp := resource.UpdateResponse{State: stateOf(t, s, plan)}
	configuredResource(t, api).Update(context.Background(), req, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Update failed: %v", resp.Diagnostics)
	}

	var mutations []string
	for _, c := range api.calls() {
		if !strings.HasPrefix(c, "GET ") {
			mutations = append(mutations, c)
		}
	}
	slices.Sort(mutations)
	want := []string{"DELETE networks/public/pn-1/tags/a", "POST networks/public/pn-1/tags"}
	if !reflect.DeepEqual(mutations, want) {
		t.Errorf("mutations = %v, want %v", mutations, want)
	}
	if body := api.bodyOf(t, "POST networks/public/pn-1/tags"); body["value"] != "c" {
		t.Errorf("added tag body = %v, want c", body)
	}
	var got publicNetworkModel
	readModel(t, resp.State, &got)
	if !reflect.DeepEqual(got, plan) {
		t.Errorf("state = %+v, want %+v", got, plan)
	}
}

// TestDelete: the network goes back to the pool through a task; already gone
// is success; attached to a server, the refusal names the cause.
func TestDelete(t *testing.T) {
	s := resourceSchema(t)
	del := func(t *testing.T, api *fakeAPI) resource.DeleteResponse {
		t.Helper()
		resp := resource.DeleteResponse{State: stateOf(t, s, networkState(types.Int64Null()))}
		configuredResource(t, api).Delete(context.Background(), resource.DeleteRequest{State: resp.State}, &resp)
		return resp
	}

	t.Run("returned to the pool", func(t *testing.T) {
		api := newFakeAPI(t)
		api.onJSON("DELETE networks/public/pn-1", map[string]any{"task_id": "l1t1"})
		api.onJSON("GET tasks/l1t1", task("l1t1", "Completed", nil))
		if resp := del(t, api); resp.Diagnostics.HasError() {
			t.Fatalf("Delete failed: %v", resp.Diagnostics)
		}
		if api.count("DELETE networks/public/pn-1?return_task=true") != 1 || api.count("GET tasks/l1t1") == 0 {
			t.Errorf("calls %v, want the delete with return_task and its task awaited", api.calls())
		}
	})

	t.Run("already gone — success", func(t *testing.T) {
		api := newFakeAPI(t)
		api.on("DELETE networks/public/pn-1", func([]byte) (int, any) { return http.StatusNotFound, nil })
		if resp := del(t, api); resp.Diagnostics.HasError() {
			t.Errorf("Delete of a gone network failed: %v", resp.Diagnostics)
		}
	})

	t.Run("in use — named", func(t *testing.T) {
		api := newFakeAPI(t)
		api.on("DELETE networks/public/pn-1", func([]byte) (int, any) {
			return http.StatusBadRequest, apiError(-19511, "NetworkIsUsed")
		})
		resp := del(t, api)
		if !resp.Diagnostics.HasError() || resp.Diagnostics.Errors()[0].Summary() != "Public Network Still In Use" {
			t.Errorf("diags = %v, want Public Network Still In Use", resp.Diagnostics)
		}
	})
}
