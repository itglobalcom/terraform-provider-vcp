// Package public_network implements the vcp_vstack_public_network resource: a
// network of public addresses issued to the project from the location pool.
package public_network

import (
	"context"
	"fmt"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	sdk "github.com/itglobalcom/vstack-cloud-panel-sdk"
	"github.com/itglobalcom/vstack-cloud-panel-sdk/entities"
)

var (
	_ resource.Resource                = &publicNetworkResource{}
	_ resource.ResourceWithConfigure   = &publicNetworkResource{}
	_ resource.ResourceWithImportState = &publicNetworkResource{}
)

// NewResource returns the vcp_vstack_public_network resource.
func NewResource() resource.Resource {
	return &publicNetworkResource{}
}

type publicNetworkResource struct {
	client *sdk.CloudClient
}

// publicNetworkModel — model of the vcp_vstack_public_network resource.
type publicNetworkModel struct {
	ID            types.String `tfsdk:"id"`
	Name          types.String `tfsdk:"name"`
	LocationID    types.String `tfsdk:"location_id"`
	Description   types.String `tfsdk:"description"`
	PrefixLength  types.Int64  `tfsdk:"prefix_length"`
	ClusterTypeID types.Int64  `tfsdk:"cluster_type_id"`
	NetworkPrefix types.String `tfsdk:"network_prefix"`
	Mask          types.Int64  `tfsdk:"mask"`
	Gateway       types.String `tfsdk:"gateway"`
	ServerIDs     types.List   `tfsdk:"server_ids"`
	GatewayIDs    types.List   `tfsdk:"gateway_ids"`
	Created       types.String `tfsdk:"created"`
	Tags          types.Set    `tfsdk:"tags"`
}

func (r *publicNetworkResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vstack_public_network"
}

func (r *publicNetworkResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Issues a network of public addresses to the project from the pool of the location. " +
			"Servers are attached to it with `vcp_server_network_attachment`, as to an isolated network. " +
			"The free networks of the pool are listed by `public_network_pool` of `vcp_locations`.\n\n" +
			"~> Only `tags` change in place. Changing any other argument returns the network to the pool and " +
			"issues another one: its addresses are lost and every interface on it has to be detached first.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "The unique identifier of the network.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The name of the network. Changing this forces a new resource.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"location_id": schema.StringAttribute{
				MarkdownDescription: "The location whose pool issues the network. Changing this forces a new resource.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			// UseStateForUnknown goes first: a change of tags marks this computed
			// value unknown, and RequiresReplace would read that as a change.
			"description": schema.StringAttribute{
				MarkdownDescription: "A description of the network. Changing this forces a new resource.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"prefix_length": schema.Int64Attribute{
				MarkdownDescription: "Prefix length of the network (e.g. `29` for `/29`), one the pool of the location " +
					"has free. Changing this forces a new resource.",
				Required:      true,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"cluster_type_id": schema.Int64Attribute{
				MarkdownDescription: "Cluster type of the pool the network is issued from; any type the pool has if " +
					"not specified. The API does not report it back, so an imported network has none in state. " +
					"Changing a value already in state forces a new resource.",
				Optional: true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.RequiresReplaceIf(clusterTypeChanged,
						"Changing a cluster type already in state forces a new resource.",
						"Changing a cluster type already in state forces a new resource."),
				},
			},
			"network_prefix": schema.StringAttribute{
				MarkdownDescription: "The network prefix (computed).",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"mask": schema.Int64Attribute{
				MarkdownDescription: "The network mask (computed).",
				Computed:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"gateway": schema.StringAttribute{
				MarkdownDescription: "Gateway address of the network (computed).",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"server_ids": schema.ListAttribute{
				MarkdownDescription: "List of server IDs attached to this network. This is a read-only attribute managed by the API.",
				Computed:            true,
				ElementType:         types.StringType,
			},
			"gateway_ids": schema.ListAttribute{
				MarkdownDescription: "List of gateway IDs attached to this network. This is a read-only attribute managed by the API.",
				Computed:            true,
				ElementType:         types.StringType,
			},
			"created": schema.StringAttribute{
				MarkdownDescription: "The date the network was issued to the project.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"tags": schema.SetAttribute{
				MarkdownDescription: "Set of tags of the network. If attribute is omitted, all existing tags will be removed.",
				Optional:            true,
				Computed:            true,
				ElementType:         types.StringType,
				Default:             setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
				PlanModifiers:       []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// clusterTypeChanged replaces the network only when both the configuration and
// the state name a cluster type: the state of an imported network has none.
func clusterTypeChanged(_ context.Context, req planmodifier.Int64Request, resp *int64planmodifier.RequiresReplaceIfFuncResponse) {
	resp.RequiresReplace = !req.StateValue.IsNull() && !req.ConfigValue.IsNull()
}

func (r *publicNetworkResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*sdk.CloudClient)
	if !ok {
		resp.Diagnostics.AddError("Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *sdk.CloudClient, got: %T.", req.ProviderData))
		return
	}
	r.client = client
}

func (r *publicNetworkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan publicNetworkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	createReq := &entities.CreatePublicNetworkRequest{
		Name:         plan.Name.ValueString(),
		LocationID:   plan.LocationID.ValueString(),
		PrefixLength: int(plan.PrefixLength.ValueInt64()),
	}
	if !plan.Description.IsNull() && !plan.Description.IsUnknown() {
		createReq.Description = plan.Description.ValueString()
	}
	if !plan.ClusterTypeID.IsNull() && !plan.ClusterTypeID.IsUnknown() {
		createReq.ClusterTypeID = int(plan.ClusterTypeID.ValueInt64())
	}

	tflog.Info(ctx, "Issuing public network", map[string]any{
		"name": createReq.Name, "location_id": createReq.LocationID, "prefix_length": createReq.PrefixLength,
	})

	network, err := r.client.CreatePublicNetworkAndWait(ctx, createReq)
	if err != nil {
		resp.Diagnostics.AddError("Error Creating Public Network",
			fmt.Sprintf("Could not issue public network '%s': %s", createReq.Name, err.Error()))
		return
	}

	// The network exists from here on: no path may return before State.Set, or
	// a failed tag call would orphan it and the next apply would issue another.
	tagsRefreshed := true
	var tags []string
	resp.Diagnostics.Append(plan.Tags.ElementsAs(ctx, &tags, false)...)
	if len(tags) > 0 {
		for _, tag := range tags {
			if err := r.client.AddPublicNetworkTag(ctx, network.ID, &sdk.AddNetworkTagRequest{Tag: tag}); err != nil {
				resp.Diagnostics.AddError("Error Adding Public Network Tag",
					fmt.Sprintf("Could not add tag %q to public network %s: %s", tag, network.ID, err.Error()))
			}
		}
		refreshed, rerr := r.client.GetPublicNetwork(ctx, network.ID)
		if rerr != nil {
			tagsRefreshed = false
			resp.Diagnostics.AddWarning("Public Network Created But Refresh Failed",
				fmt.Sprintf("Public network %s was issued, but reading it back failed: %s. "+
					"State was saved from the create response and will be refreshed on the next plan.",
					network.ID, rerr.Error()))
		} else {
			network = refreshed
		}
	}

	state := mapPublicNetwork(network, plan.ClusterTypeID)
	if !tagsRefreshed {
		state.Tags = plan.Tags
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *publicNetworkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state publicNetworkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	network, err := r.client.GetPublicNetwork(ctx, state.ID.ValueString())
	if err != nil {
		if sdk.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Error Reading Public Network",
			fmt.Sprintf("Could not read public network %s: %s", state.ID.ValueString(), err.Error()))
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, mapPublicNetwork(network, state.ClusterTypeID))...)
}

// Update changes the tags; every other argument but cluster_type_id is
// RequiresReplace, and cluster_type_id reaches here only to be recorded.
func (r *publicNetworkResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state publicNetworkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	networkID := state.ID.ValueString()
	if !plan.Tags.Equal(state.Tags) {
		planTags := tagsOf(ctx, plan.Tags, &resp.Diagnostics)
		stateTags := tagsOf(ctx, state.Tags, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		for _, tag := range planTags {
			if slices.Contains(stateTags, tag) {
				continue
			}
			if err := r.client.AddPublicNetworkTag(ctx, networkID, &sdk.AddNetworkTagRequest{Tag: tag}); err != nil {
				resp.Diagnostics.AddError("Error Adding Tag",
					fmt.Sprintf("Could not add tag %s to public network %s: %s", tag, networkID, err.Error()))
				return
			}
		}
		for _, tag := range stateTags {
			if slices.Contains(planTags, tag) {
				continue
			}
			if err := r.client.DeletePublicNetworkTag(ctx, networkID, tag); err != nil {
				resp.Diagnostics.AddError("Error Removing Tag",
					fmt.Sprintf("Could not remove tag %s from public network %s: %s", tag, networkID, err.Error()))
				return
			}
		}
	}

	network, err := r.client.GetPublicNetwork(ctx, networkID)
	if err != nil {
		resp.Diagnostics.AddError("Error Reading Public Network",
			fmt.Sprintf("Could not read public network %s: %s", networkID, err.Error()))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, mapPublicNetwork(network, plan.ClusterTypeID))...)
}

func (r *publicNetworkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state publicNetworkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	networkID := state.ID.ValueString()
	tflog.Info(ctx, "Returning public network to the pool", map[string]any{"id": networkID})

	if err := r.client.DeletePublicNetworkAndWait(ctx, networkID); err != nil {
		if sdk.IsNotFound(err) {
			tflog.Info(ctx, "Public network already gone, treating as success", map[string]any{"id": networkID})
			return
		}
		if sdk.IsNetworkInUse(err) {
			resp.Diagnostics.AddError("Public Network Still In Use",
				fmt.Sprintf("Public network %s is still attached to a gateway or server, so the API refuses to return it "+
					"to the pool.\n\nIf the connections are managed by Terraform (vcp_server_network_attachment), remove "+
					"those resources in the same or a prior apply — Terraform will detach before deleting.\n"+
					"Connections made outside Terraform must be detached manually first.\n\nAPI error: %s",
					networkID, err.Error()))
			return
		}
		resp.Diagnostics.AddError("Error Deleting Public Network",
			fmt.Sprintf("Could not return public network %s to the pool: %s", networkID, err.Error()))
	}
}

// ImportState imports the network by its ID.
func (r *publicNetworkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// tagsOf returns the elements of a tag set; a null set has none.
func tagsOf(ctx context.Context, set types.Set, diags *diag.Diagnostics) []string {
	tags := []string{}
	if set.IsNull() || set.IsUnknown() {
		return tags
	}
	diags.Append(set.ElementsAs(ctx, &tags, false)...)
	return tags
}

// mapPublicNetwork transfers the API network into the resource model. The API
// does not report the cluster type, so the known one is passed through.
func mapPublicNetwork(network *entities.PublicNetwork, clusterTypeID types.Int64) publicNetworkModel {
	return publicNetworkModel{
		ID:            types.StringValue(network.ID),
		Name:          types.StringValue(network.Name),
		LocationID:    types.StringValue(network.LocationID),
		Description:   types.StringValue(network.Description),
		PrefixLength:  types.Int64Value(int64(network.PrefixLength)),
		ClusterTypeID: clusterTypeID,
		NetworkPrefix: types.StringValue(network.NetworkPrefix),
		Mask:          types.Int64Value(int64(network.Mask)),
		Gateway:       types.StringValue(network.Gateway),
		ServerIDs:     stringList(network.ServerIDs),
		GatewayIDs:    stringList(network.GatewayIDs),
		Created:       types.StringValue(network.Created),
		Tags:          stringSet(network.Tags),
	}
}

func stringList(values []string) types.List {
	elements := make([]attr.Value, len(values))
	for i, v := range values {
		elements[i] = types.StringValue(v)
	}
	return types.ListValueMust(types.StringType, elements)
}

func stringSet(values []string) types.Set {
	elements := make([]attr.Value, len(values))
	for i, v := range values {
		elements[i] = types.StringValue(v)
	}
	return types.SetValueMust(types.StringType, elements)
}
