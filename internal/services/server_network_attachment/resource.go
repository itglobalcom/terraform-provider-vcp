// Package server_network_attachment implements the vcp_server_network_attachment
// resource: a connection between a server and a network of the project (an
// isolated network or a public network issued from the pool). Modelled as a
// standalone resource so Terraform tears the attachment down before either the
// server or the network, allowing a shared network to be deleted in one apply.
package server_network_attachment

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/itglobalcom/terraform-provider-vcp/internal/locks"
	sdk "github.com/itglobalcom/vstack-cloud-panel-sdk"
	"github.com/itglobalcom/vstack-cloud-panel-sdk/entities"
)

var (
	_ resource.Resource                   = &attachmentResource{}
	_ resource.ResourceWithConfigure      = &attachmentResource{}
	_ resource.ResourceWithImportState    = &attachmentResource{}
	_ resource.ResourceWithValidateConfig = &attachmentResource{}
	_ resource.ResourceWithModifyPlan     = &attachmentResource{}
)

func NewResource() resource.Resource {
	return &attachmentResource{}
}

type attachmentResource struct {
	client *sdk.CloudClient
}

// attachmentModel — model of the vcp_server_network_attachment resource.
type attachmentModel struct {
	ID          types.Int64  `tfsdk:"id"`
	ServerID    types.String `tfsdk:"server_id"`
	NetworkID   types.String `tfsdk:"network_id"`
	IPAddress   types.String `tfsdk:"ip_address"`
	IPAddresses types.List   `tfsdk:"ip_addresses"`
	MAC         types.String `tfsdk:"mac"`
	Mask        types.Int64  `tfsdk:"mask"`
}

func (r *attachmentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_server_network_attachment"
}

func (r *attachmentResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Attaches a server to a network of the project: an isolated network " +
			"(`vcp_network`) or a public network issued from the location pool (`vcp_vstack_public_network`). " +
			"The interface gets one address, or several with `ip_addresses`.\n\n" +
			"~> Changing `server_id`, `network_id` or `ip_address` replaces the interface. A change of " +
			"`ip_addresses` is applied in place where the location reports `multiple_ips` (see `vcp_locations`) " +
			"and replaces the interface elsewhere.",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				MarkdownDescription: "NIC ID.",
				Computed:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"server_id": schema.StringAttribute{
				MarkdownDescription: "ID of the server. Changing this forces a new resource.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"network_id": schema.StringAttribute{
				MarkdownDescription: "ID of the isolated network or of the public network of the project. " +
					"Changing this forces a new resource.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			// UseStateForUnknown goes first: an in-place change of ip_addresses marks
			// this computed value unknown, and RequiresReplace would read that as a
			// change of the address and replace the interface.
			"ip_address": schema.StringAttribute{
				MarkdownDescription: "IP address on the network; with `ip_addresses`, the first of them. " +
					"Auto-assigned if neither is specified. Conflicts with `ip_addresses`. " +
					"Changing this forces a new resource.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown(), stringplanmodifier.RequiresReplace()},
			},
			"ip_addresses": schema.ListAttribute{
				MarkdownDescription: "Every IP address of the interface on the network, the first one equal to " +
					"`ip_address`. Set it to give the interface several addresses — at most `max_ipv4_per_nic` of " +
					"the location (see `vcp_locations`). With neither this nor `ip_address` set, the platform " +
					"assigns one address. Conflicts with `ip_address`.\n\n" +
					"~> A change is applied in place only where the location reports `multiple_ips`; elsewhere " +
					"it replaces the interface.",
				Optional:      true,
				Computed:      true,
				ElementType:   types.StringType,
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
				Validators: []validator.List{
					listvalidator.SizeAtLeast(1),
					listvalidator.UniqueValues(),
					listvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
				},
			},
			"mac": schema.StringAttribute{
				MarkdownDescription: "MAC address (computed).",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"mask": schema.Int64Attribute{
				MarkdownDescription: "Network mask (computed).",
				Computed:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *attachmentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *attachmentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan attachmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	serverID := plan.ServerID.ValueString()
	defer locks.Server(serverID)()
	createReq := &entities.CreateNICRequest{NetworkID: plan.NetworkID.ValueString()}
	if !plan.IPAddress.IsNull() && !plan.IPAddress.IsUnknown() && plan.IPAddress.ValueString() != "" {
		createReq.IPAddress = plan.IPAddress.ValueString()
	}
	if !plan.IPAddresses.IsNull() && !plan.IPAddresses.IsUnknown() {
		resp.Diagnostics.Append(plan.IPAddresses.ElementsAs(ctx, &createReq.IPAddresses, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	tflog.Info(ctx, "Attaching server to network", map[string]any{
		"server_id": serverID, "network_id": plan.NetworkID.ValueString(),
	})

	// Snapshot NIC ids first: if the create succeeds but the wait fails (e.g.
	// the server wedges Busy past the timeout), the new NIC can still be
	// located and recorded instead of being leaked.
	before, snapErr := r.client.GetServerNICs(ctx, serverID)

	nic, err := r.client.CreateServerNICAndWait(ctx, serverID, createReq)
	if err != nil {
		resp.Diagnostics.AddError("Error Attaching Server To Network",
			fmt.Sprintf("Could not attach server %s to network %s: %s", serverID, plan.NetworkID.ValueString(), err.Error()))
		if snapErr == nil {
			if orphan := findNewNIC(ctx, r.client, serverID, before); orphan != nil {
				resp.Diagnostics.Append(resp.State.Set(ctx, mapNIC(serverID, orphan))...)
				resp.Diagnostics.AddWarning("Attachment Recorded Despite Error",
					fmt.Sprintf("NIC %d exists on server %s and was recorded in state; the resource is tainted and the next apply replaces it.", orphan.ID, serverID))
			}
		}
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, mapNIC(serverID, nic))...)
}

// findNewNIC returns the only NIC whose id was not on the server in the
// `before` snapshot, or nil when there is none or more than one. Matching by
// network and address would be ambiguous: a server may have two interfaces in
// one network, and an auto-assigned address is not known in advance.
func findNewNIC(ctx context.Context, client *sdk.CloudClient, serverID string, before []entities.NIC) *entities.NIC {
	after, err := client.GetServerNICs(ctx, serverID)
	if err != nil {
		return nil
	}
	return newNIC(before, after)
}

// newNIC returns the only NIC of `after` whose id is absent from `before`, or nil.
func newNIC(before, after []entities.NIC) *entities.NIC {
	known := make(map[int]bool, len(before))
	for _, nic := range before {
		known[nic.ID] = true
	}
	var found *entities.NIC
	for i := range after {
		if known[after[i].ID] {
			continue
		}
		if found != nil {
			return nil
		}
		found = &after[i]
	}
	return found
}

// ValidateConfig refuses ip_address beside ip_addresses: both describe the
// addresses of one interface, and the API takes only one of them.
func (r *attachmentResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config attachmentModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !config.IPAddress.IsNull() && !config.IPAddresses.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("ip_address"), "Conflicting Attributes",
			"ip_address and ip_addresses both set the addresses of the interface. Set ip_addresses alone — "+
				"its first element is the address ip_address would hold.")
	}
}

// ModifyPlan decides how a change of ip_addresses is applied: in place where
// the location of the server reports multiple_ips, by replacing the interface
// elsewhere — the API refuses to change the addresses of an interface there.
func (r *attachmentResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Null plan = destroy; null state = create.
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}

	var config, plan, state attachmentModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// A new server or network replaces the interface anyway.
	if !addressesChanged(config.IPAddresses, state.IPAddresses) ||
		!plan.ServerID.Equal(state.ServerID) || !plan.NetworkID.Equal(state.NetworkID) {
		return
	}

	inPlace, err := r.locationHasMultipleIPs(ctx, state.ServerID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Error Reading Server Location",
			fmt.Sprintf("Could not find out whether the location of server %s changes interface addresses in place: %s",
				state.ServerID.ValueString(), err.Error()))
		return
	}
	if !inPlace {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("ip_addresses"))
		return
	}

	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("ip_address"), firstAddress(plan.IPAddresses))...)
}

// addressesChanged reports whether the configured addresses differ from the
// state; a value not known yet counts as a change.
func addressesChanged(config, state types.List) bool {
	if config.IsNull() {
		return false
	}
	return config.IsUnknown() || !config.Equal(state)
}

// firstAddress is the planned value of ip_address for planned ip_addresses:
// their first element, unknown until the list is known.
func firstAddress(addresses types.List) types.String {
	if addresses.IsUnknown() || addresses.IsNull() {
		return types.StringUnknown()
	}
	elements := addresses.Elements()
	if len(elements) == 0 {
		return types.StringUnknown()
	}
	first, ok := elements[0].(types.String)
	if !ok || first.IsNull() {
		return types.StringUnknown()
	}
	return first
}

// locationHasMultipleIPs reports whether the location of the server reports
// multiple_ips. Without a configured client nothing can be asked, and the
// answer is the one that never applies a change the API would refuse.
func (r *attachmentResource) locationHasMultipleIPs(ctx context.Context, serverID string) (bool, error) {
	if r.client == nil {
		return false, nil
	}
	server, err := r.client.GetServer(ctx, serverID)
	if err != nil {
		return false, err
	}
	locations, err := r.client.GetLocations(ctx)
	if err != nil {
		return false, err
	}
	for _, location := range locations {
		if location.ID == server.LocationID {
			return location.MultipleIPs, nil
		}
	}
	return false, fmt.Errorf("location %s of the server is not in the list of locations", server.LocationID)
}

func (r *attachmentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state attachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	serverID := state.ServerID.ValueString()
	nic, err := r.client.GetServerNIC(ctx, serverID, int(state.ID.ValueInt64()))
	if err != nil {
		if sdk.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Error Reading Server Network Attachment",
			fmt.Sprintf("Could not read NIC %d on server %s: %s", state.ID.ValueInt64(), serverID, err.Error()))
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, mapNIC(serverID, nic))...)
}

// Update changes the addresses of the interface; every other settable field
// is RequiresReplace and never reaches here.
func (r *attachmentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state attachmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	serverID := state.ServerID.ValueString()
	nicID := int(state.ID.ValueInt64())

	if plan.IPAddresses.IsNull() || plan.IPAddresses.IsUnknown() || plan.IPAddresses.Equal(state.IPAddresses) {
		nic, err := r.client.GetServerNIC(ctx, serverID, nicID)
		if err != nil {
			resp.Diagnostics.AddError("Error Reading Server Network Attachment",
				fmt.Sprintf("Could not read NIC %d on server %s: %s", nicID, serverID, err.Error()))
			return
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, mapNIC(serverID, nic))...)
		return
	}

	var addresses []string
	resp.Diagnostics.Append(plan.IPAddresses.ElementsAs(ctx, &addresses, false)...)
	if resp.Diagnostics.HasError() {
		return
	}

	defer locks.Server(serverID)()
	tflog.Info(ctx, "Changing addresses of server network attachment", map[string]any{
		"server_id": serverID, "nic_id": nicID, "ip_addresses": addresses,
	})
	nic, err := r.client.UpdateServerNICAndWait(ctx, serverID, nicID, &entities.UpdateNICRequest{IPAddresses: addresses})
	if err != nil {
		resp.Diagnostics.AddError("Error Updating Server Network Attachment",
			fmt.Sprintf("Could not change the addresses of NIC %d on server %s: %s", nicID, serverID, err.Error()))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, mapNIC(serverID, nic))...)
}

func (r *attachmentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state attachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	serverID := state.ServerID.ValueString()
	defer locks.Server(serverID)()

	// The backend can answer HTTP 500 (not 404) when deleting a NIC that is
	// already gone, so probe first: a missing NIC means there is nothing to do.
	if _, err := r.client.GetServerNIC(ctx, serverID, int(state.ID.ValueInt64())); sdk.IsNotFound(err) {
		tflog.Info(ctx, "Server network attachment already gone, treating as success",
			map[string]any{"server_id": serverID, "nic_id": state.ID.ValueInt64()})
		return
	}

	if err := r.client.DeleteServerNICAndWait(ctx, serverID, int(state.ID.ValueInt64())); err != nil {
		if sdk.IsNotFound(err) {
			tflog.Info(ctx, "Server network attachment already gone, treating as success",
				map[string]any{"server_id": serverID, "nic_id": state.ID.ValueInt64()})
			return
		}
		resp.Diagnostics.AddError("Error Detaching Server From Network",
			fmt.Sprintf("Could not delete NIC %d on server %s: %s", state.ID.ValueInt64(), serverID, err.Error()))
	}
}

// ImportState parses "server_id:nic_id" and lets Read populate the rest.
func (r *attachmentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.SplitN(req.ID, ":", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		resp.Diagnostics.AddError("Invalid Import ID",
			fmt.Sprintf("Expected import ID in the form 'server_id:nic_id', got: %q", req.ID))
		return
	}
	nicID, err := strconv.Atoi(parts[1])
	if err != nil || nicID <= 0 {
		resp.Diagnostics.AddError("Invalid Import ID",
			fmt.Sprintf("NIC ID must be a positive integer, got: %q", parts[1]))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("server_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), int64(nicID))...)
}

// mapNIC transfers the API NIC fields into the resource model.
func mapNIC(serverID string, nic *entities.NIC) attachmentModel {
	return attachmentModel{
		ID:          types.Int64Value(int64(nic.ID)),
		ServerID:    types.StringValue(serverID),
		NetworkID:   types.StringValue(nic.NetworkID),
		IPAddress:   types.StringValue(nic.IPAddress),
		IPAddresses: addressList(nic),
		MAC:         types.StringValue(nic.MAC),
		Mask:        types.Int64Value(int64(nic.Mask)),
	}
}

// addressList maps the addresses of the NIC into a list. A platform released
// before the interface could hold several addresses leaves ip_addresses out;
// its interface holds the one address in ip_address.
func addressList(nic *entities.NIC) types.List {
	addresses := nic.IPAddresses
	if len(addresses) == 0 && nic.IPAddress != "" {
		addresses = []string{nic.IPAddress}
	}
	values := make([]attr.Value, len(addresses))
	for i, address := range addresses {
		values[i] = types.StringValue(address)
	}
	return types.ListValueMust(types.StringType, values)
}
