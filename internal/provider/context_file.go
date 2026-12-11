package provider

// lakehousebox_context_file: one text file of a context repository (#4861, #4870): a catalog's (notes, query recipes,
// metrics.yaml, the catalog's metric definitions that its hosted agents read and never change) or the organisation's
// (definitions and conventions across its catalogs; its admins write it). Each apply that changes the file is one
// recorded change with its message, in the same history the account page shows, with diff and undo. A write carries the
// version the plan read (base_blob): a file someone changed meanwhile on the account page stops the apply
// (context_changed) instead of being overwritten, and a create refuses to replace a file that already exists (import it).
// A person's own context (/v1/me) is theirs and their analyst's, not an organisation's configuration: not managed here.
// AGENTS.md is lakehousebox_catalog_agents_md.

import (
	"context"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type contextFileModel struct {
	ID      types.String `tfsdk:"id"`
	Catalog types.String `tfsdk:"catalog"`
	Org     types.String `tfsdk:"org"`
	Path    types.String `tfsdk:"path"`
	Text    types.String `tfsdk:"text"`
	Message types.String `tfsdk:"message"`
	Blob    types.String `tfsdk:"blob"`
}

type contextFileAPI struct {
	File struct {
		Path    string `json:"path"`
		Present bool   `json:"present"`
		Text    string `json:"text"`
		Blob    string `json:"blob"`
	} `json:"file"`
}

type contextFileResource struct{ c *Client }

func newContextFileResource() resource.Resource { return &contextFileResource{} }

func (r *contextFileResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_context_file"
}

func (r *contextFileResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "One text file of a context repository: a catalog's (notes, query recipes, metrics.yaml) or the " +
			"organisation's (conventions across its catalogs). Every change is a recorded commit with its message, " +
			"reviewable and undoable on the account page. A file changed meanwhile elsewhere stops the apply " +
			"(context_changed). Destroying it removes the file; its history stays.",
		Attributes: map[string]schema.Attribute{
			"id":      schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"catalog": schema.StringAttribute{Optional: true, Description: "The catalog (name or id). Set catalog or org.", PlanModifiers: replaceStr},
			"org":     schema.StringAttribute{Optional: true, Description: "The organisation (id or handle): its context, written by its admins.", PlanModifiers: replaceStr},
			"path":    schema.StringAttribute{Required: true, Description: "e.g. metrics.yaml, notes/orders.md (not AGENTS.md: lakehousebox_catalog_agents_md).", PlanModifiers: replaceStr},
			"text":    schema.StringAttribute{Required: true, Description: "The whole file (file(\"context/metrics.yaml\")). UTF-8, at most 256 KB."},
			"message": schema.StringAttribute{Optional: true, Computed: true, PlanModifiers: []planmodifier.String{messageUnlessText{}},
				Description: "Why: kept with each change of the text (default: \"Applied with OpenTofu\"). A new message alone changes nothing."},
			"blob": schema.StringAttribute{Computed: true, Description: "The version written (the guard of the next change).",
				PlanModifiers: []planmodifier.String{blobUnlessText{}}},
		},
	}
}

// blobUnlessText: the blob stays the state's while the text does not change (no "(known after apply)" on every plan)
type blobUnlessText struct{}

func (blobUnlessText) Description(context.Context) string {
	return "the state's blob while the text is the same"
}
func (blobUnlessText) MarkdownDescription(context.Context) string {
	return "the state's blob while the text is the same"
}
func (blobUnlessText) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() {
		return
	}
	var planText, stateText types.String
	req.Plan.GetAttribute(ctx, path.Root("text"), &planText)
	req.State.GetAttribute(ctx, path.Root("text"), &stateText)
	if planText.Equal(stateText) {
		resp.PlanValue = req.StateValue
	}
}

// messageUnlessText: the message is recorded with a change of the text; a new message over the same text is no change
// (an imported file, whose message the API does not keep, plans nothing)
type messageUnlessText struct{}

func (messageUnlessText) Description(context.Context) string {
	return "the state's message while the text is the same"
}
func (messageUnlessText) MarkdownDescription(context.Context) string {
	return "the state's message while the text is the same"
}
func (messageUnlessText) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.State.Raw.IsNull() {
		if req.PlanValue.IsUnknown() {
			resp.PlanValue = types.StringValue("Applied with OpenTofu")
		}
		return
	}
	var planText, stateText types.String
	req.Plan.GetAttribute(ctx, path.Root("text"), &planText)
	req.State.GetAttribute(ctx, path.Root("text"), &stateText)
	if planText.Equal(stateText) {
		resp.PlanValue = req.StateValue
	} else if req.PlanValue.IsUnknown() {
		resp.PlanValue = types.StringValue("Applied with OpenTofu")
	}
}

func (r *contextFileResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configure(req, resp)
}

// base: the route of the file's repository, and the id's scope part
func (m *contextFileModel) base() (route, scope string) {
	if known(m.Org) && m.Org.ValueString() != "" {
		return "/v1/orgs/" + url.PathEscape(m.Org.ValueString()) + "/context/file", "org:" + m.Org.ValueString()
	}
	return "/v1/warehouses/" + url.PathEscape(m.Catalog.ValueString()) + "/context/file", m.Catalog.ValueString()
}

func (m *contextFileModel) message() string {
	if known(m.Message) && strings.TrimSpace(m.Message.ValueString()) != "" {
		return m.Message.ValueString()
	}
	return "Applied with OpenTofu"
}

// writeBody: base_blob nil = the file must not exist yet (a create never replaces someone's file); a blob = only that version
func (m *contextFileModel) writeBody(base *string) map[string]any {
	b := map[string]any{"path": m.Path.ValueString(), "text": m.Text.ValueString(), "message": m.message()}
	if base == nil {
		b["base_blob"] = nil
	} else {
		b["base_blob"] = *base
	}
	return b
}

func (r *contextFileResource) check(m *contextFileModel) string {
	hasCat, hasOrg := known(m.Catalog) && m.Catalog.ValueString() != "", known(m.Org) && m.Org.ValueString() != ""
	switch {
	case hasCat == hasOrg:
		return "set exactly one of catalog and org"
	case strings.EqualFold(m.Path.ValueString(), "AGENTS.md"):
		return "AGENTS.md is lakehousebox_catalog_agents_md"
	}
	return ""
}

func (r *contextFileResource) write(ctx context.Context, m *contextFileModel, base *string) error {
	route, _ := m.base()
	var out struct {
		File struct {
			Blob string `json:"blob"`
		} `json:"file"`
	}
	if err := r.c.Do(ctx, "PUT", route, nil, m.writeBody(base), &out); err != nil {
		return err
	}
	m.Blob = types.StringValue(out.File.Blob)
	return nil
}

func (r *contextFileResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m contextFileModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if msg := r.check(&m); msg != "" {
		resp.Diagnostics.AddError("LakehouseBox: context file", msg)
		return
	}
	if err := r.write(ctx, &m, nil); err != nil {
		apiErr(&resp.Diagnostics, "write context file "+m.Path.ValueString(), err)
		return
	}
	_, scope := m.base()
	m.ID = types.StringValue(scope + "|" + m.Path.ValueString())
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *contextFileResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m contextFileModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	route, _ := m.base()
	var out contextFileAPI
	if err := r.c.Do(ctx, "GET", route, url.Values{"path": {m.Path.ValueString()}}, nil, &out); err != nil {
		if NotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		apiErr(&resp.Diagnostics, "read context file "+m.Path.ValueString(), err)
		return
	}
	if !out.File.Present {
		resp.State.RemoveResource(ctx) // removed outside OpenTofu: the next apply writes it again
		return
	}
	if m.Text.ValueString() != out.File.Text {
		m.Text = types.StringValue(out.File.Text)
	}
	m.Blob = types.StringValue(out.File.Blob)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *contextFileResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state contextFileModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID, plan.Blob = state.ID, state.Blob
	if !plan.Text.Equal(state.Text) {
		base := state.Blob.ValueString()
		if err := r.write(ctx, &plan, &base); err != nil {
			apiErr(&resp.Diagnostics, "write context file "+plan.Path.ValueString(), err)
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete carries the state's blob too (base_blob): a file someone changed after the plan read it is not removed, the
// destroy stops with context_changed (as an update does). A file already gone is no error.
func (r *contextFileResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m contextFileModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	route, _ := m.base()
	q := url.Values{"path": {m.Path.ValueString()}, "message": {"Removed with OpenTofu"}}
	if known(m.Blob) && m.Blob.ValueString() != "" {
		q.Set("base_blob", m.Blob.ValueString())
	}
	err := r.c.Do(ctx, "DELETE", route, q, nil, nil)
	if e, ok := err.(*APIError); ok && e.Code == "context_changed" {
		// the guard also refuses when the file is no longer there: that is the destroy's own result, not a conflict
		var cur contextFileAPI
		if r.c.Do(ctx, "GET", route, url.Values{"path": {m.Path.ValueString()}}, nil, &cur) == nil && !cur.File.Present {
			return
		}
	}
	if err != nil && !NotFound(err) {
		apiErr(&resp.Diagnostics, "remove context file "+m.Path.ValueString(), err)
	}
}

// `tofu import lakehousebox_context_file.x '<catalog>|<path>'` or `'org:<org>|<path>'`; Read fills text and blob.
func (r *contextFileResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	scope, p, ok := splitID(req.ID)
	if !ok {
		resp.Diagnostics.AddError("LakehouseBox: import context file", "the id is <catalog>|<path> or org:<org>|<path>, got "+req.ID)
		return
	}
	m := contextFileModel{ID: types.StringValue(req.ID), Path: types.StringValue(p), Catalog: types.StringNull(),
		Org: types.StringNull(), Text: types.StringValue(""), Message: types.StringValue(""), Blob: types.StringNull()}
	if strings.HasPrefix(scope, "org:") {
		m.Org = types.StringValue(strings.TrimPrefix(scope, "org:"))
	} else {
		m.Catalog = types.StringValue(scope)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
