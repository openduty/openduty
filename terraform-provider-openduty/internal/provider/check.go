package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type checkResource struct{ c *Client }

func newHTTPCheck() resource.Resource { return &checkResource{} }

type checkModel struct {
	ID              types.String `tfsdk:"id"`
	ServiceID       types.String `tfsdk:"service_id"`
	Name            types.String `tfsdk:"name"`
	Target          types.String `tfsdk:"target"`
	IntervalSeconds types.Int64  `tfsdk:"interval_seconds"`
	TimeoutSeconds  types.Int64  `tfsdk:"timeout_seconds"`
	Method          types.String `tfsdk:"method"`
	Keyword         types.String `tfsdk:"keyword"`
	Enabled         types.Bool   `tfsdk:"enabled"`
}

func (r *checkResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_http_check"
}

func (r *checkResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A basic HTTP check that raises an incident on its service when the URL stops answering. Credentials, journeys and other check kinds are not managed here, so a header or password never passes through Terraform state.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"service_id": schema.StringAttribute{Required: true, Description: "Service the check belongs to. Changing it replaces the check.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"name": schema.StringAttribute{Required: true},
			"target": schema.StringAttribute{Required: true, Description: "An http or https URL, without credentials. Changing it replaces the check (the server keeps the address fixed, so its history stays with one address).",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"interval_seconds": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(60), Description: "Seconds between runs. At least 10."},
			"timeout_seconds":  schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(10), Description: "Must be below the interval."},
			"method": schema.StringAttribute{Optional: true, Description: "GET, HEAD, POST, PUT, PATCH, DELETE or OPTIONS. Leave out for the server default (GET).",
				Validators: []validator.String{stringvalidator.OneOf("GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS")}},
			"keyword": schema.StringAttribute{Optional: true, Description: "Text that must appear in the response body."},
			"enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true), Description: "A disabled check does not run."},
		},
	}
}

func (r *checkResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = clientOf(req.ProviderData, &resp.Diagnostics)
}

func (m checkModel) config() map[string]any {
	cfg := map[string]any{}
	if !m.Method.IsNull() && m.Method.ValueString() != "" {
		cfg["method"] = m.Method.ValueString()
	}
	if !m.Keyword.IsNull() && m.Keyword.ValueString() != "" {
		cfg["keyword"] = m.Keyword.ValueString()
	}
	return cfg
}

func (r *checkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m checkModel
	if resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	in := map[string]any{"service_id": m.ServiceID.ValueString(), "name": m.Name.ValueString(), "kind": "http", "target": m.Target.ValueString(),
		"interval_seconds": m.IntervalSeconds.ValueInt64(), "timeout_seconds": m.TimeoutSeconds.ValueInt64(), "config": m.config()}
	var out struct{ ID string }
	if err := r.c.do(ctx, "POST", "/api/v1/checks", in, &out); err != nil {
		resp.Diagnostics.AddError("Could not create the check", err.Error())
		return
	}
	m.ID = types.StringValue(out.ID)
	if !m.Enabled.ValueBool() {
		if err := r.c.do(ctx, "PATCH", "/api/v1/checks/"+out.ID, map[string]any{"enabled": false}, nil); err != nil {
			// Keep the check that now exists in state, so the next apply does not create a second one.
			resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
			resp.Diagnostics.AddError("The check was created but could not be disabled", err.Error())
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *checkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m checkModel
	if resp.Diagnostics.Append(req.State.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	var l struct {
		C []struct {
			ID, Name, Kind, Target string
			ServiceID              string          `json:"service_id"`
			Interval               int64           `json:"interval_seconds"`
			Timeout                int64           `json:"timeout_seconds"`
			Enabled                bool            `json:"enabled"`
			Config                 json.RawMessage `json:"config"`
		} `json:"checks"`
	}
	if err := r.c.do(ctx, "GET", "/api/v1/checks", nil, &l); err != nil {
		resp.Diagnostics.AddError("Could not read checks", err.Error())
		return
	}
	for _, c := range l.C {
		if c.ID != m.ID.ValueString() {
			continue
		}
		if c.Kind != "http" {
			resp.Diagnostics.AddError("Not an HTTP check", fmt.Sprintf("That check is a %s check, which this resource does not manage.", c.Kind))
			return
		}
		var cfg map[string]any
		_ = json.Unmarshal(c.Config, &cfg)
		m.ServiceID, m.Name, m.Target = types.StringValue(c.ServiceID), types.StringValue(c.Name), types.StringValue(c.Target)
		m.IntervalSeconds, m.TimeoutSeconds, m.Enabled = types.Int64Value(c.Interval), types.Int64Value(c.Timeout), types.BoolValue(c.Enabled)
		m.Method, m.Keyword = types.StringNull(), types.StringNull()
		if v, ok := cfg["method"].(string); ok && v != "" {
			m.Method = types.StringValue(strings.ToUpper(v))
		}
		if v, ok := cfg["keyword"].(string); ok && v != "" {
			m.Keyword = types.StringValue(v)
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
		return
	}
	resp.State.RemoveResource(ctx)
}

func (r *checkResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, st checkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.ID = st.ID
	// config replaces the whole set of options, which is what lets an option be removed again. Credentials are
	// left alone: the server keeps them unless secrets or clear_secrets is sent.
	in := map[string]any{"name": m.Name.ValueString(), "interval_seconds": m.IntervalSeconds.ValueInt64(), "timeout_seconds": m.TimeoutSeconds.ValueInt64(),
		"config": m.config(), "enabled": m.Enabled.ValueBool()}
	if err := r.c.do(ctx, "PATCH", "/api/v1/checks/"+m.ID.ValueString(), in, nil); err != nil {
		resp.Diagnostics.AddError("Could not update the check", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *checkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m checkModel
	if resp.Diagnostics.Append(req.State.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.do(ctx, "DELETE", "/api/v1/checks/"+m.ID.ValueString(), nil, nil); err != nil && !IsNotFound(err) {
		resp.Diagnostics.AddError("Could not delete the check", err.Error())
	}
}

func (r *checkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}
