package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type serviceResource struct{ c *Client }

func newService() resource.Resource { return &serviceResource{} }

type serviceModel struct {
	ID                 types.String `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	Slug               types.String `tfsdk:"slug"`
	EscalationPolicyID types.String `tfsdk:"escalation_policy_id"`
	AutoResolve        types.Bool   `tfsdk:"auto_resolve"`
	RunbookURL         types.String `tfsdk:"runbook_url"`
	IngestToken        types.String `tfsdk:"ingest_token"`
}

func (r *serviceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_service"
}

func (r *serviceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Something that can raise alerts and be paged for. A service that has incidents or alerts is kept as history and cannot be deleted: remove it from state instead, or archive it in OpenDuty.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true},
			"slug": schema.StringAttribute{Required: true, Description: "Short unique name. Changing it replaces the service.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"escalation_policy_id": schema.StringAttribute{Required: true, Description: "Who is paged from now on. Incidents already open keep the policy they were opened with."},
			"auto_resolve":         schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true), Description: "Resolve an incident when its alerts clear."},
			"runbook_url":          schema.StringAttribute{Optional: true, Description: "An https link shown on incidents. Leave out for none."},
			"ingest_token": schema.StringAttribute{Computed: true, Sensitive: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				Description: "The token that sends alerts to this service. The server shows it once, when the service is created, so it is empty for an imported service; rotate it in OpenDuty if you need a new one. It is kept in the state file, so protect the state."},
		},
	}
}

func (r *serviceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = clientOf(req.ProviderData, &resp.Diagnostics)
}

func (r *serviceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m serviceModel
	if resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	in := map[string]any{"name": m.Name.ValueString(), "slug": m.Slug.ValueString(), "escalation_policy_id": m.EscalationPolicyID.ValueString(),
		"auto_resolve": m.AutoResolve.ValueBool(), "runbook_url": m.RunbookURL.ValueString()}
	var out struct {
		ID    string `json:"id"`
		Token string `json:"ingest_token"`
	}
	if err := r.c.do(ctx, "POST", "/api/v1/services", in, &out); err != nil {
		resp.Diagnostics.AddError("Could not create the service", err.Error())
		return
	}
	m.ID, m.IngestToken = types.StringValue(out.ID), types.StringValue(out.Token)
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *serviceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m serviceModel
	if resp.Diagnostics.Append(req.State.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	var l struct {
		S []struct {
			ID, Name, Slug string
			Policy         string `json:"escalation_policy_id"`
			Auto           bool   `json:"auto_resolve"`
			Runbook        string `json:"runbook_url"`
		} `json:"services"`
	}
	if err := r.c.do(ctx, "GET", "/api/v1/services?archived=include", nil, &l); err != nil {
		resp.Diagnostics.AddError("Could not read services", err.Error())
		return
	}
	for _, s := range l.S {
		if s.ID != m.ID.ValueString() {
			continue
		}
		m.Name, m.Slug, m.EscalationPolicyID, m.AutoResolve = types.StringValue(s.Name), types.StringValue(s.Slug), types.StringValue(s.Policy), types.BoolValue(s.Auto)
		m.RunbookURL = types.StringNull()
		if s.Runbook != "" {
			m.RunbookURL = types.StringValue(s.Runbook)
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
		return
	}
	resp.State.RemoveResource(ctx)
}

func (r *serviceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, st serviceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m.ID, m.IngestToken = st.ID, st.IngestToken
	in := map[string]any{"name": m.Name.ValueString(), "escalation_policy_id": m.EscalationPolicyID.ValueString(),
		"auto_resolve": m.AutoResolve.ValueBool(), "runbook_url": m.RunbookURL.ValueString()} // "" clears the link
	if err := r.c.do(ctx, "PATCH", "/api/v1/services/"+m.ID.ValueString(), in, nil); err != nil {
		resp.Diagnostics.AddError("Could not update the service", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, m)...)
}

func (r *serviceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m serviceModel
	if resp.Diagnostics.Append(req.State.Get(ctx, &m)...); resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.do(ctx, "DELETE", "/api/v1/services/"+m.ID.ValueString(), nil, nil); err != nil && !IsNotFound(err) {
		resp.Diagnostics.AddError("Could not delete the service", err.Error())
	}
}

func (r *serviceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}
