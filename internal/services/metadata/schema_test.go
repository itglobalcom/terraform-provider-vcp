package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	sdk "github.com/itglobalcom/vstack-cloud-panel-sdk"
)

// readLocations reads vcp_locations against a fake answering the location
// list with body.
func readLocations(t *testing.T, body string) locationsListModel {
	t.Helper()
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/locations" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	config, err := sdk.NewConfig("test-token", srv.URL)
	if err != nil {
		t.Fatalf("building the SDK config: %v", err)
	}
	client, err := sdk.NewClient(config)
	if err != nil {
		t.Fatalf("building the SDK client: %v", err)
	}

	ds := NewLocationsDataSource().(*locationsDataSource)
	var configureResp datasource.ConfigureResponse
	ds.Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &configureResp)
	var schemaResp datasource.SchemaResponse
	ds.Schema(ctx, datasource.SchemaRequest{}, &schemaResp)
	s := schemaResp.Schema
	objectType := s.Type().TerraformType(ctx).(tftypes.Object)

	resp := datasource.ReadResponse{State: tfsdk.State{Schema: s, Raw: tftypes.NewValue(objectType, nil)}}
	ds.Read(ctx, datasource.ReadRequest{Config: tfsdk.Config{Schema: s, Raw: tftypes.NewValue(objectType, nil)}}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("reading the data source: %v", resp.Diagnostics)
	}
	var got locationsListModel
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("reading the state back: %v", diags)
	}
	return got
}

// TestLocationsDataSource_AddressesAndPool maps what a configuration needs to
// choose a location for several addresses and a public network: multiple_ips,
// max_ipv4_per_nic and the free networks of the pool, each pool entry with its
// fields in place. A platform released before them leaves the fields out; the
// location then reads as without multiple_ips and with an empty pool — a list,
// not null, so length() over it works. The nested schema and the model must
// agree, or the state cannot be set.
func TestLocationsDataSource_AddressesAndPool(t *testing.T) {
	got := readLocations(t, `{"locations":[
		{"id":"dc-1","multiple_ips":true,"max_ipv4_per_nic":8,"public_network_pool":[
			{"prefix_length":29,"cluster_type_id":2,"free":5},
			{"prefix_length":28,"cluster_type_id":3,"free":1}]},
		{"id":"dc-old"}]}`)

	if len(got.Locations) != 2 {
		t.Fatalf("got %d locations, want 2", len(got.Locations))
	}
	current, old := got.Locations[0], got.Locations[1]

	if !current.MultipleIPs.Equal(types.BoolValue(true)) || !current.MaxIPv4PerNIC.Equal(types.Int64Value(8)) {
		t.Errorf("dc-1 multiple_ips %v, max_ipv4_per_nic %v; want true, 8", current.MultipleIPs, current.MaxIPv4PerNIC)
	}
	wantPool := []publicNetworkPoolModel{
		{PrefixLength: types.Int64Value(29), ClusterTypeID: types.Int64Value(2), Free: types.Int64Value(5)},
		{PrefixLength: types.Int64Value(28), ClusterTypeID: types.Int64Value(3), Free: types.Int64Value(1)},
	}
	if !reflect.DeepEqual(current.PublicNetworkPool, wantPool) {
		t.Errorf("dc-1 public_network_pool = %+v, want %+v", current.PublicNetworkPool, wantPool)
	}

	if !old.MultipleIPs.Equal(types.BoolValue(false)) || !old.MaxIPv4PerNIC.Equal(types.Int64Value(0)) {
		t.Errorf("dc-old multiple_ips %v, max_ipv4_per_nic %v; want false, 0", old.MultipleIPs, old.MaxIPv4PerNIC)
	}
	if old.PublicNetworkPool == nil || len(old.PublicNetworkPool) != 0 {
		t.Errorf("dc-old public_network_pool = %#v, want an empty list", old.PublicNetworkPool)
	}
}
