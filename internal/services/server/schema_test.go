package vstack_server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/defaults"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	sdk "github.com/itglobalcom/vstack-cloud-panel-sdk"
)

// TestServerResourceSchema_TagsIsSet guards against a regression: `tags` must
// be a Set (unordered). It used to be a List, and since the API returns tags
// in a different order, apply failed with "Provider produced inconsistent
// result after apply".
func TestServerResourceSchema_TagsIsSet(t *testing.T) {
	var resp resource.SchemaResponse
	NewServerResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)

	attr, ok := resp.Schema.Attributes["tags"]
	if !ok {
		t.Fatal(`server resource schema has no "tags" attribute`)
	}
	if _, ok := attr.(schema.SetAttribute); !ok {
		t.Fatalf(`server "tags" must be schema.SetAttribute (order-insensitive), got %T`, attr)
	}
}

// TestServerResourceSchema_UnorderedCollectionsAreSets guards ssh_key_ids and
// applications_ids: both are order-insensitive to the API and carry
// RequiresReplace, so as Lists a pure reorder in config would plan a
// destructive server replacement.
func TestServerResourceSchema_UnorderedCollectionsAreSets(t *testing.T) {
	var resp resource.SchemaResponse
	NewServerResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)

	for _, name := range []string{"ssh_key_ids", "applications_ids"} {
		attr, ok := resp.Schema.Attributes[name]
		if !ok {
			t.Fatalf("server resource schema has no %q attribute", name)
		}
		if _, ok := attr.(schema.SetAttribute); !ok {
			t.Errorf("server %q must be schema.SetAttribute (order-insensitive), got %T", name, attr)
		}
	}
}

// TestServerResourceSchema_Applications pins the applications block and its
// outcome: the attr.Type maps must match the nested schema (a mismatch fails
// only at apply), parameter values are secrets, and the outcome carries no
// application sign-in.
func TestServerResourceSchema_Applications(t *testing.T) {
	ctx := context.Background()
	s := serverSchema(t)

	apps, ok := s.Attributes["applications"].(schema.ListNestedAttribute)
	if !ok {
		t.Fatalf(`"applications" must be schema.ListNestedAttribute, got %T`, s.Attributes["applications"])
	}
	if !apps.Optional || apps.Computed {
		t.Errorf("applications: Optional=%v Computed=%v, want an optional, non-computed block", apps.Optional, apps.Computed)
	}
	if got := apps.NestedObject.Type().(types.ObjectType).AttrTypes; !reflect.DeepEqual(got, applicationAttrTypes) {
		t.Errorf("applications schema types %v differ from applicationAttrTypes %v", got, applicationAttrTypes)
	}
	params := apps.NestedObject.Attributes["parameters"].(schema.MapAttribute)
	if !params.Sensitive {
		t.Error("applications[].parameters must be Sensitive: it carries application secrets")
	}
	issue := apps.NestedObject.Attributes["issue_llm_key"].(schema.BoolAttribute)
	if issue.Default == nil {
		t.Fatal("applications[].issue_llm_key has no default")
	}
	var defResp defaults.BoolResponse
	issue.Default.DefaultBool(ctx, defaults.BoolRequest{}, &defResp)
	if !defResp.PlanValue.Equal(types.BoolValue(false)) {
		t.Errorf("applications[].issue_llm_key defaults to %s, want false", defResp.PlanValue)
	}
	if !strings.Contains(apps.MarkdownDescription, "applications_ids") {
		t.Error("applications description must name the conflict with applications_ids")
	}
	if ids := s.Attributes["applications_ids"].(schema.SetAttribute); !strings.Contains(ids.MarkdownDescription, "`applications`") {
		t.Error("applications_ids description must name the conflict with applications")
	}

	inst, ok := s.Attributes["application_installations"].(schema.ListNestedAttribute)
	if !ok {
		t.Fatalf(`"application_installations" must be schema.ListNestedAttribute, got %T`, s.Attributes["application_installations"])
	}
	if !inst.Computed || inst.Optional || inst.Required {
		t.Errorf("application_installations must be computed only")
	}
	if got := inst.NestedObject.Type().(types.ObjectType).AttrTypes; !reflect.DeepEqual(got, applicationInstallationAttrTypes) {
		t.Errorf("application_installations schema types %v differ from applicationInstallationAttrTypes %v", got, applicationInstallationAttrTypes)
	}
	for name := range inst.NestedObject.Attributes {
		if name != "id" && name != "state" && name != "outcome_reason" && name != "llm_key_id" {
			t.Errorf("application_installations carries %q: the application sign-in is not kept in state", name)
		}
	}
}

// TestServerDataSource_NICAddresses reads vcp_server against a fake server
// card: nics[].ip_addresses carries every address in the order of the API, the
// first equal to ip_address, and is an empty list — not null — where the API
// leaves it out, so a config indexing or measuring it does not fail. The
// schema of nics and the model must agree, or the state cannot be set.
func TestServerDataSource_NICAddresses(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/servers/srv-1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"server":{"id":"srv-1","location_id":"dc-1","state":"Active","nics":[
			{"id":11,"network_id":"net-1","ip_address":"10.0.0.7","ip_addresses":["10.0.0.7","10.0.0.8"],"mac":"aa"},
			{"id":12,"network_id":"net-2","ip_address":"10.1.0.5","mac":"bb"}]}}`))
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

	ds := NewServerDataSource().(*serverDataSource)
	var configureResp datasource.ConfigureResponse
	ds.Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, &configureResp)
	var schemaResp datasource.SchemaResponse
	ds.Schema(ctx, datasource.SchemaRequest{}, &schemaResp)
	s := schemaResp.Schema
	objectType := s.Type().TerraformType(ctx).(tftypes.Object)
	values := map[string]tftypes.Value{}
	for name, typ := range objectType.AttributeTypes {
		values[name] = tftypes.NewValue(typ, nil)
	}
	values["id"] = tftypes.NewValue(tftypes.String, "srv-1")

	resp := datasource.ReadResponse{State: tfsdk.State{Schema: s, Raw: tftypes.NewValue(objectType, nil)}}
	ds.Read(ctx, datasource.ReadRequest{Config: tfsdk.Config{Schema: s, Raw: tftypes.NewValue(objectType, values)}}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("reading the data source: %v", resp.Diagnostics)
	}
	var got serverDataModel
	if diags := resp.State.Get(ctx, &got); diags.HasError() {
		t.Fatalf("reading the state back: %v", diags)
	}

	if len(got.NICs) != 2 {
		t.Fatalf("got %d NICs, want 2", len(got.NICs))
	}
	want := types.ListValueMust(types.StringType, []attr.Value{types.StringValue("10.0.0.7"), types.StringValue("10.0.0.8")})
	if !got.NICs[0].IPAddresses.Equal(want) {
		t.Errorf("nics[0].ip_addresses = %v, want %v", got.NICs[0].IPAddresses, want)
	}
	if empty := got.NICs[1].IPAddresses; empty.IsNull() || len(empty.Elements()) != 0 {
		t.Errorf("nics[1].ip_addresses = %v, want an empty list", empty)
	}
}
