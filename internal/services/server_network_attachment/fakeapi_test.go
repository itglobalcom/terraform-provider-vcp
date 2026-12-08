package server_network_attachment

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	rsschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	sdk "github.com/itglobalcom/vstack-cloud-panel-sdk"
)

// A fake vStack API answering the routes a test registers, and the scaffolding
// that drives the resource against it. It reaches what an acceptance test
// cannot without a location of each kind: the in-place change of addresses and
// the replacement, the body the provider sends, a NIC creation whose wait fails.

type fakeAPI struct {
	*httptest.Server

	mu sync.Mutex
	// routes answers "METHOD path" (path without /api/v1/ and the query) with
	// a status and a body to encode.
	routes map[string]func(body []byte) (int, any)
	// requests records every call as "METHOD path[?query]" and bodies its body.
	requests []string
	bodies   []string
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	api := &fakeAPI{routes: map[string]func([]byte) (int, any){}}
	api.Server = httptest.NewServer(http.HandlerFunc(api.route))
	t.Cleanup(api.Close)
	return api
}

// on registers the answer to "METHOD path".
func (a *fakeAPI) on(route string, answer func(body []byte) (int, any)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.routes[route] = answer
}

// onJSON registers a fixed 200 answer.
func (a *fakeAPI) onJSON(route string, body any) {
	a.on(route, func([]byte) (int, any) { return http.StatusOK, body })
}

func (a *fakeAPI) route(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	call := r.Method + " " + p
	if r.URL.RawQuery != "" {
		call += "?" + r.URL.RawQuery
	}

	a.mu.Lock()
	a.requests = append(a.requests, call)
	a.bodies = append(a.bodies, string(body))
	answer, ok := a.routes[r.Method+" "+p]
	a.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(apiError(-1, "no route "+call))
		return
	}
	status, out := answer(body)
	w.WriteHeader(status)
	if out != nil {
		_ = json.NewEncoder(w).Encode(out)
	}
}

// apiError is the error envelope of the API.
func apiError(code int, message string) map[string]any {
	return map[string]any{"errors": []map[string]any{{"code": code, "message": message}}}
}

// client builds an SDK client pointed at the fake: the waits poll at once and
// nothing is retried, so a refusal reaches the resource as it was answered.
func (a *fakeAPI) client(t *testing.T) *sdk.CloudClient {
	t.Helper()
	config, err := sdk.NewConfig("test-token", a.URL,
		sdk.WithPollingInterval(time.Millisecond),
		sdk.WithPollingTimeout(2*time.Second),
		sdk.WithMaxRetries(0),
	)
	if err != nil {
		t.Fatalf("building the SDK config: %v", err)
	}
	client, err := sdk.NewClient(config)
	if err != nil {
		t.Fatalf("building the SDK client: %v", err)
	}
	return client
}

func (a *fakeAPI) calls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.requests...)
}

// count returns how many recorded calls are exactly the given one.
func (a *fakeAPI) count(call string) int {
	n := 0
	for _, c := range a.calls() {
		if c == call {
			n++
		}
	}
	return n
}

// bodyOf decodes the body of the only call that is exactly the given one.
func (a *fakeAPI) bodyOf(t *testing.T, call string) map[string]any {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	var found []string
	for i, c := range a.requests {
		if c == call {
			found = append(found, a.bodies[i])
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d calls %q, want 1: %v", len(found), call, a.requests)
	}
	out := map[string]any{}
	if err := json.Unmarshal([]byte(found[0]), &out); err != nil {
		t.Fatalf("decoding the body of %q: %v", call, err)
	}
	return out
}

// task answers with a finished task of the given state.
func task(id, state string, fields map[string]any) map[string]any {
	t := map[string]any{"id": id, "type": "test", "is_completed": state}
	for k, v := range fields {
		t[k] = v
	}
	return map[string]any{"task": t}
}

// ============================================================================
// Driving the resource
// ============================================================================

func configuredResource(t *testing.T, api *fakeAPI) *attachmentResource {
	t.Helper()
	res := NewResource().(*attachmentResource)
	if api == nil {
		return res
	}
	resp := resource.ConfigureResponse{}
	res.Configure(context.Background(), resource.ConfigureRequest{ProviderData: api.client(t)}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("configuring the resource: %v", resp.Diagnostics)
	}
	return res
}

func resourceSchema(t *testing.T) rsschema.Schema {
	t.Helper()
	resp := resource.SchemaResponse{}
	NewResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("reading the schema: %v", resp.Diagnostics)
	}
	return resp.Schema
}

func stateOf(t *testing.T, s rsschema.Schema, model any) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	state := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	if diags := state.Set(ctx, model); diags.HasError() {
		t.Fatalf("building the state: %v", diags)
	}
	return state
}

func planOf(t *testing.T, s rsschema.Schema, model any) tfsdk.Plan {
	t.Helper()
	return tfsdk.Plan{Schema: s, Raw: stateOf(t, s, model).Raw}
}

func configOf(t *testing.T, s rsschema.Schema, model any) tfsdk.Config {
	t.Helper()
	return tfsdk.Config{Schema: s, Raw: stateOf(t, s, model).Raw}
}

func emptyState(s rsschema.Schema) tfsdk.State {
	return tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(context.Background()), nil)}
}

func readModel(t *testing.T, state tfsdk.State, into any) {
	t.Helper()
	if state.Raw.IsNull() {
		t.Fatal("the resource left no state behind")
	}
	if diags := state.Get(context.Background(), into); diags.HasError() {
		t.Fatalf("reading the state back: %v", diags)
	}
}
