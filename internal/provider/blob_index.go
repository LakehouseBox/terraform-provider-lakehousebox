package provider

// lakehousebox_blob_index: a blob index rule (POST, GET and DELETE /v1/indexes): every file uploaded under a prefix of
// the catalog's file bucket becomes one row of a table, its columns read by extractors (basic, image, filename_time,
// path_parts, constant). The API changes a rule only by making a new one, so every attribute replaces it. Destroying it
// stops the indexing: the table, its rows and the files stay.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type blobIndexAPI struct {
	IndexID     string            `json:"index_id"`
	Name        string            `json:"name"`
	Prefix      string            `json:"prefix"`
	Table       string            `json:"table"`
	Extractors  json.RawMessage   `json:"extractors"`
	Rename      map[string]string `json:"rename"`
	PollSeconds int64             `json:"poll_seconds"`
	OrderedKeys bool              `json:"ordered_keys"`
}

type blobIndexModel struct {
	ID                types.String `tfsdk:"id"`
	Catalog           types.String `tfsdk:"catalog"`
	Name              types.String `tfsdk:"name"`
	Prefix            types.String `tfsdk:"prefix"`
	Table             types.String `tfsdk:"table"`
	Extractors        types.String `tfsdk:"extractors"`
	Rename            types.Map    `tfsdk:"rename"`
	PollSeconds       types.Int64  `tfsdk:"poll_seconds"`
	OrderedKeys       types.Bool   `tfsdk:"ordered_keys"`
	RollSeconds       types.Int64  `tfsdk:"roll_seconds"`
	InactivitySeconds types.Int64  `tfsdk:"inactivity_seconds"`
}

type blobIndexResource struct{ c *Client }

func newBlobIndexResource() resource.Resource { return &blobIndexResource{} }

func (r *blobIndexResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_blob_index"
}

func (r *blobIndexResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A blob index rule: each file uploaded under prefix of the catalog's file bucket becomes one row of " +
			"table, its columns read by extractors. A change makes a new rule (the API has no edit). Destroying it stops " +
			"the indexing; the table, its rows and the files stay.",
		Attributes: map[string]schema.Attribute{
			"id":      schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"catalog": schema.StringAttribute{Required: true, Description: "The catalog (name or id).", PlanModifiers: replaceStr},
			"name":    schema.StringAttribute{Required: true, PlanModifiers: replaceStr},
			"prefix": schema.StringAttribute{Optional: true, Computed: true, Description: "The folder watched (camera/); the whole bucket when left out.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()}},
			"table": schema.StringAttribute{Required: true, Description: "namespace.table; it must exist (a migration makes it).", PlanModifiers: replaceStr},
			// the state's spelling is planned while it is the same rule (an import stores what the API answers, such as a
			// filename_time's default tz), so only another list of extractors replaces the rule
			"extractors": schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{
				sameMeaning{same: func(a, b string) bool { return sameExtractors([]byte(a), []byte(b)) }, what: "the stored extractors while they are the same rule"},
				stringplanmodifier.RequiresReplace()},
				Description: "jsonencode([...]) of the extractors: \"basic\", \"image\", or objects such as {type = \"path_parts\", pattern = \"…\"}."},
			"rename": schema.MapAttribute{Optional: true, ElementType: types.StringType, Description: "An extracted column -> the table's column.",
				PlanModifiers: []planmodifier.Map{mapplanmodifier.RequiresReplace()}},
			"poll_seconds": schema.Int64Attribute{Optional: true, Computed: true, Description: "How often the prefix is listed (default 60, floor 30).",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace(), int64planmodifier.UseStateForUnknown()}},
			"ordered_keys": schema.BoolAttribute{Optional: true, Computed: true, Description: "The keys sort by time (dated folders): each poll lists from the newest.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace(), boolplanmodifier.UseStateForUnknown()}},
			// creation-time only: sent when the rule is made, never read back, never a replacement (an imported rule whose
			// configuration sets them is not made again; as lakehousebox_sql_sink's create_table)
			"roll_seconds":       schema.Int64Attribute{Optional: true, Description: "When it is made: commit found files every N seconds (default 300, floor 60)."},
			"inactivity_seconds": schema.Int64Attribute{Optional: true, Description: "When it is made: also commit once nothing new was found for N seconds."},
		},
	}
}

func (r *blobIndexResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configure(req, resp)
}

// extractorsNorm: the extractors as the API keeps them, so `["basic", "image"]` and the stored
// `[{"type": "basic"}, {"type": "image"}]` are the same rule (no replacement planned after a refresh)
func extractorsNorm(raw []byte) (any, bool) {
	var v []any
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	for i, e := range v {
		if s, ok := e.(string); ok {
			v[i] = map[string]any{"type": s}
		}
		if o, ok := v[i].(map[string]any); ok && o["type"] == "filename_time" {
			if _, has := o["tz"]; !has {
				o["tz"] = "UTC" // the API's default, stored with the rule
			}
		}
	}
	return v, true
}

// extractorsCanon: the stored extractors in the form jsonencode writes them: an extractor that is only its type is its
// name ({"type": "basic"} -> "basic"), objects with their keys sorted, no spaces. A configuration's
// jsonencode(["basic", "image"]) is then the same text as the state (an attribute the configuration sets cannot be
// replanned to the state's spelling), so a refresh or an import plans no replacement.
func extractorsCanon(raw []byte) string {
	var v []any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	for i, e := range v {
		if o, ok := e.(map[string]any); ok && len(o) == 1 {
			if t, ok := o["type"].(string); ok {
				v[i] = t
			}
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

func sameExtractors(a, b []byte) bool {
	x, ok1 := extractorsNorm(a)
	y, ok2 := extractorsNorm(b)
	return ok1 && ok2 && reflect.DeepEqual(x, y)
}

func (m *blobIndexModel) fill(ctx context.Context, a *blobIndexAPI) {
	m.ID, m.Name, m.Table = types.StringValue(a.IndexID), types.StringValue(a.Name), types.StringValue(a.Table)
	m.Prefix, m.PollSeconds, m.OrderedKeys = types.StringValue(a.Prefix), types.Int64Value(a.PollSeconds), types.BoolValue(a.OrderedKeys)
	if !known(m.Extractors) || !sameExtractors([]byte(m.Extractors.ValueString()), a.Extractors) {
		m.Extractors = types.StringValue(extractorsCanon(a.Extractors))
	}
	if len(a.Rename) > 0 {
		m.Rename, _ = types.MapValueFrom(ctx, types.StringType, a.Rename)
	} else if !known(m.Rename) || len(m.Rename.Elements()) > 0 {
		m.Rename = types.MapNull(types.StringType) // a configured {} stays {}
	}
}

func (r *blobIndexResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m blobIndexModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var ext any
	if err := json.Unmarshal([]byte(m.Extractors.ValueString()), &ext); err != nil {
		resp.Diagnostics.AddError("LakehouseBox: blob index", "extractors is JSON (jsonencode([...])): "+err.Error())
		return
	}
	b := map[string]any{"name": m.Name.ValueString(), "warehouse": m.Catalog.ValueString(), "table": m.Table.ValueString(),
		"extractors": ext, "prefix": ""}
	if known(m.Prefix) {
		b["prefix"] = m.Prefix.ValueString()
	}
	if known(m.Rename) {
		rn := map[string]string{}
		m.Rename.ElementsAs(ctx, &rn, false)
		b["rename"] = rn
	}
	for k, v := range map[string]types.Int64{"poll_seconds": m.PollSeconds, "roll_seconds": m.RollSeconds, "inactivity_seconds": m.InactivitySeconds} {
		if known(v) {
			b[k] = v.ValueInt64()
		}
	}
	if known(m.OrderedKeys) && m.OrderedKeys.ValueBool() {
		b["ordered_keys"] = true
	}
	var a blobIndexAPI
	if err := r.c.Do(ctx, "POST", "/v1/indexes", nil, b, &a); err != nil {
		apiErr(&resp.Diagnostics, "create index "+m.Name.ValueString(), err)
		return
	}
	if err := r.c.Do(ctx, "GET", "/v1/indexes/"+a.IndexID, nil, nil, &a); err != nil {
		apiErr(&resp.Diagnostics, "read index "+m.Name.ValueString(), err)
		return
	}
	m.fill(ctx, &a)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *blobIndexResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m blobIndexModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var a blobIndexAPI
	if err := r.c.Do(ctx, "GET", "/v1/indexes/"+m.ID.ValueString(), nil, nil, &a); err != nil {
		if NotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		apiErr(&resp.Diagnostics, "read index "+m.Name.ValueString(), err)
		return
	}
	m.fill(ctx, &a)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// every attribute replaces the rule: an update only carries the creation-time values into the state
func (r *blobIndexResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan blobIndexModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *blobIndexResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m blobIndexModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if err := r.c.Do(ctx, "DELETE", "/v1/indexes/"+m.ID.ValueString(), nil, nil, nil); err != nil && !NotFound(err) {
		apiErr(&resp.Diagnostics, "delete index "+m.Name.ValueString(), err)
	}
}

// `tofu import lakehousebox_blob_index.x '<catalog>|<name or id>'`; Read fills the rest. The rule is looked up among
// that catalog's own (GET /v1/indexes?warehouse=): GET /v1/indexes/<name> answers a rule of that name in ANY catalog the
// key reads, so it could hand this resource, and its destroy, another catalog's rule.
func (r *blobIndexResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	cat, ref, ok := splitID(req.ID)
	if !ok {
		resp.Diagnostics.AddError("LakehouseBox: import index", "the id is <catalog>|<name or id>, got "+req.ID)
		return
	}
	var list struct {
		Indexes []blobIndexAPI `json:"indexes"`
	}
	if err := r.c.Do(ctx, "GET", "/v1/indexes", url.Values{"warehouse": {cat}}, nil, &list); err != nil {
		apiErr(&resp.Diagnostics, "import index "+ref, err)
		return
	}
	var found []blobIndexAPI
	for _, a := range list.Indexes {
		if a.IndexID != "" && (a.IndexID == ref || a.Name == ref) {
			found = append(found, a)
		}
	}
	if len(found) != 1 {
		resp.Diagnostics.AddError("LakehouseBox: import index "+ref,
			fmt.Sprintf("catalog %s has %d index rules with that name or id (lhbox index list shows them)", cat, len(found)))
		return
	}
	m := blobIndexModel{Catalog: types.StringValue(cat), Extractors: types.StringNull(), Rename: types.MapNull(types.StringType),
		RollSeconds: types.Int64Null(), InactivitySeconds: types.Int64Null()}
	m.fill(ctx, &found[0])
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
