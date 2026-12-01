package main

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	axonopsClient "terraform-provider-axonops/client"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const (
	defaultRollingRestartTimeout     = "5m"
	defaultRollingRestartParallelism = 1
)

// defaultRestartScripts are the scripts the AxonOps server assigns to a
// cluster that was never configured. The API has no reset, so Delete writes
// them back.
var defaultRestartScripts = map[string]string{
	"cassandra": "echo 'stopping cassandra';\nsudo service cassandra stop; \nwhile [ `ss -l | grep {{.comp_listen_address}}:{{.comp_native_transport_port}} | wc -l` -gt 0 ]; \n do echo 'cassandra is still UP'; \n sleep 3;\ndone && \necho 'cassandra is now DOWN';\n\necho 'starting cassandra';\nsudo service cassandra start; \nwhile [ `ss -l | grep {{.comp_listen_address}}:{{.comp_native_transport_port}} | wc -l` -lt 1 ];  \n do echo 'cassandra is still DOWN'; \n sleep 3; \ndone && \necho 'cassandra is now UP' ",
	"dse":       "echo 'stopping dse';\nsudo service dse stop; \nwhile [ `ss -l | grep {{.comp_listen_address}}:{{.comp_native_transport_port}} | wc -l` -gt 0 ]; \n do echo 'dse is still UP'; \n sleep 3;\ndone && \necho 'dse is now DOWN';\n\necho 'starting dse';\nsudo service dse start; \nwhile [ `ss -l | grep {{.comp_listen_address}}:{{.comp_native_transport_port}} | wc -l` -lt 1 ];  \n do echo 'dse is still DOWN'; \n sleep 3; \ndone && \necho 'dse is now UP' ",
}

var _ resource.Resource = (*cassandraRollingRestartSettingsResource)(nil)
var _ resource.ResourceWithImportState = (*cassandraRollingRestartSettingsResource)(nil)

type cassandraRollingRestartSettingsResource struct {
	client *axonopsClient.AxonopsHttpClient
}

func NewCassandraRollingRestartSettingsResource() resource.Resource {
	return &cassandraRollingRestartSettingsResource{}
}

func (r *cassandraRollingRestartSettingsResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(*axonopsClient.AxonopsHttpClient)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *axonopsClient.AxonopsHttpClient, got: %T.", req.ProviderData),
		)
		return
	}

	r.client = client
}

func (r *cassandraRollingRestartSettingsResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cassandra_rolling_restart_settings"
}

func (r *cassandraRollingRestartSettingsResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	// The server stores parallelism as int16 and runs anything below 1 as 1.
	parallelism := func(description string) schema.Int64Attribute {
		return schema.Int64Attribute{
			Optional:    true,
			Computed:    true,
			Default:     int64default.StaticInt64(defaultRollingRestartParallelism),
			Description: description,
			Validators:  []validator.Int64{int64validator.Between(1, math.MaxInt16)},
		}
	}

	resp.Schema = schema.Schema{
		Description: "Manages the rolling restart settings of a Cassandra or DSE cluster, including the script AxonOps runs on each node. " +
			"Changing these settings does not restart any node and does not affect restarts that are already scheduled. " +
			"There is one setting per cluster; deleting the resource restores the AxonOps default script and values. " +
			"Requires an AxonOps admin or super user role.",
		Attributes: map[string]schema.Attribute{
			"cluster_name": schema.StringAttribute{
				Required:      true,
				Description:   "Name of the cluster in AxonOps. Changing it destroys and recreates the settings.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"cluster_type": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Default:       stringdefault.StaticString("cassandra"),
				Description:   "Cluster type: cassandra or dse. Defaults to cassandra. Changing it destroys and recreates the settings.",
				Validators:    []validator.String{cassandraOnlyClusterTypeValidator()},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"restart_script": schema.StringAttribute{
				Required: true,
				Description: "Shell script the AxonOps agent runs on each node to restart it. It should return only once the node is back up, because the restart then moves on to the next node. " +
					"AxonOps replaces placeholders such as {{.comp_listen_address}} and {{.comp_native_transport_port}} with the values of the node. " +
					"Do not put secrets in it: it is shown in plan and debug output, and stored in plain text in the Terraform state and in AxonOps.",
				Validators: []validator.String{notBlankValidator()},
			},
			"script_execution_timeout": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(defaultRollingRestartTimeout),
				Description: "Stored default for how long the script may run on one node before the restart fails, as a number with a single unit (s, m, h, d or w), e.g. \"90s\" or \"15m\". Compound values such as \"1h30m\" are not supported. Default: 5m",
				Validators:  []validator.String{singleUnitDurationValidator()},
			},
			"dc_parallelism":   parallelism("Stored default for how many datacenters to restart at the same time, from 1 to 32767. Default: 1"),
			"rack_parallelism": parallelism("Stored default for how many racks to restart at the same time within a datacenter, from 1 to 32767. Default: 1"),
			"node_parallelism": parallelism("Stored default for how many nodes to restart at the same time within a rack, from 1 to 32767. Values above 1 take several replicas down together. Default: 1"),
		},
	}
}

type cassandraRollingRestartSettingsResourceData struct {
	ClusterName            types.String `tfsdk:"cluster_name"`
	ClusterType            types.String `tfsdk:"cluster_type"`
	RestartScript          types.String `tfsdk:"restart_script"`
	ScriptExecutionTimeout types.String `tfsdk:"script_execution_timeout"`
	DCParallelism          types.Int64  `tfsdk:"dc_parallelism"`
	RackParallelism        types.Int64  `tfsdk:"rack_parallelism"`
	NodeParallelism        types.Int64  `tfsdk:"node_parallelism"`
}

// setFrom copies the settings reported by the API into the model.
func (d *cassandraRollingRestartSettingsResourceData) setFrom(s *axonopsClient.RollingRestartSettings) {
	d.RestartScript = types.StringValue(s.RestartScript)
	d.ScriptExecutionTimeout = types.StringValue(preferPriorDuration(d.ScriptExecutionTimeout.ValueString(), s.ScriptExecutionTimeout))
	d.DCParallelism = types.Int64Value(s.DCParallelism)
	d.RackParallelism = types.Int64Value(s.RackParallelism)
	d.NodeParallelism = types.Int64Value(s.NodeParallelism)
}

func (r *cassandraRollingRestartSettingsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data cassandraRollingRestartSettingsResourceData

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.apply(ctx, data); err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to set rolling restart settings: %s", err))
		return
	}

	tflog.Info(ctx, "Created Cassandra rolling restart settings resource")

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// apply writes the planned settings and waits until reads report them.
func (r *cassandraRollingRestartSettingsResource) apply(ctx context.Context, data cassandraRollingRestartSettingsResourceData) error {
	clusterType, clusterName := data.ClusterType.ValueString(), data.ClusterName.ValueString()
	want := axonopsClient.RollingRestartSettings{
		RestartScript:          data.RestartScript.ValueString(),
		ScriptExecutionTimeout: data.ScriptExecutionTimeout.ValueString(),
		DCParallelism:          data.DCParallelism.ValueInt64(),
		RackParallelism:        data.RackParallelism.ValueInt64(),
		NodeParallelism:        data.NodeParallelism.ValueInt64(),
	}

	if err := r.client.UpdateRollingRestartSettings(ctx, clusterType, clusterName, want); err != nil {
		return err
	}

	_, err := confirmWrite(ctx, "rolling restart settings", func(ctx context.Context) (struct{}, bool, error) {
		got, err := r.client.GetRollingRestartSettings(ctx, clusterType, clusterName)
		if err != nil {
			return struct{}{}, false, err
		}
		same := got.RestartScript == want.RestartScript &&
			durationsEqual(got.ScriptExecutionTimeout, want.ScriptExecutionTimeout) &&
			got.DCParallelism == want.DCParallelism &&
			got.RackParallelism == want.RackParallelism &&
			got.NodeParallelism == want.NodeParallelism
		return struct{}{}, same, nil
	})
	return err
}

func (r *cassandraRollingRestartSettingsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data cassandraRollingRestartSettingsResourceData

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	got, err := r.client.GetRollingRestartSettings(ctx, data.ClusterType.ValueString(), data.ClusterName.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read rolling restart settings: %s", err))
		return
	}
	data.setFrom(got)

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *cassandraRollingRestartSettingsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data cassandraRollingRestartSettingsResourceData

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.apply(ctx, data); err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update rolling restart settings: %s", err))
		return
	}

	tflog.Info(ctx, "Updated Cassandra rolling restart settings resource")

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *cassandraRollingRestartSettingsResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data cassandraRollingRestartSettingsResourceData

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	clusterType := data.ClusterType.ValueString()
	script, ok := defaultRestartScripts[clusterType]
	if !ok {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to reset rolling restart settings: no default script for cluster type %q", clusterType))
		return
	}

	err := r.client.UpdateRollingRestartSettings(ctx, clusterType, data.ClusterName.ValueString(), axonopsClient.RollingRestartSettings{
		RestartScript:          script,
		ScriptExecutionTimeout: defaultRollingRestartTimeout,
		DCParallelism:          defaultRollingRestartParallelism,
		RackParallelism:        defaultRollingRestartParallelism,
		NodeParallelism:        defaultRollingRestartParallelism,
	})
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to reset rolling restart settings: %s", err))
		return
	}

	tflog.Info(ctx, "Deleted (reset) Cassandra rolling restart settings resource")
}

// ImportState imports the rolling restart settings of a cluster.
// Import ID format: cluster_type/cluster_name
func (r *cassandraRollingRestartSettingsResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) != 2 || parts[1] == "" || !slices.Contains(cassandraOnlyClusterTypes, parts[0]) {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected import ID format: cluster_type/cluster_name\nwhere cluster_type is cassandra or dse, got: %s", req.ID),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cluster_type"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cluster_name"), parts[1])...)
}
