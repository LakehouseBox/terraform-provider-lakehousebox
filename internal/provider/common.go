package provider

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
)

func configure(req resource.ConfigureRequest, resp *resource.ConfigureResponse) *Client {
	if req.ProviderData == nil {
		return nil
	}
	c, ok := req.ProviderData.(*Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("got %T", req.ProviderData))
	}
	return c
}

func apiErr(d *diag.Diagnostics, what string, err error) {
	d.AddError("LakehouseBox: "+what, err.Error())
}

var durRe = regexp.MustCompile(`^\s*(\d+)\s*([smhd]?)\s*$`)

// seconds of a duration string (15m, 1h, 90s, 3600)
func seconds(v string) (int64, error) {
	m := durRe.FindStringSubmatch(v)
	if m == nil {
		return 0, fmt.Errorf("a duration is a number with s, m, h or d (15m, 1h), got %q", v)
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	return n * map[string]int64{"": 1, "s": 1, "m": 60, "h": 3600, "d": 86400}[m[2]], nil
}

// dur: seconds in the largest unit that divides them exactly (900 -> 15m, 86400 -> 1d, 90 -> 90s), the spelling a
// configuration most likely uses, so a sink read back after an import plans no change against `every = "15m"`
func dur(n int64) string {
	for _, u := range []struct {
		s string
		n int64
	}{{"d", 86400}, {"h", 3600}, {"m", 60}} {
		if n != 0 && n%u.n == 0 {
			return strconv.FormatInt(n/u.n, 10) + u.s
		}
	}
	return strconv.FormatInt(n, 10) + "s"
}

// sameMeaning: a plan modifier that keeps the state's spelling of a string while it means the same as the
// configuration's (an imported prompt without the file's trailing newline, extractors stored in their long form), so a
// refresh or an import plans no change and no replacement. Put it before RequiresReplace.
type sameMeaning struct {
	same func(cfg, state string) bool
	what string
}

func (s sameMeaning) Description(context.Context) string         { return s.what }
func (s sameMeaning) MarkdownDescription(context.Context) string { return s.what }
func (s sameMeaning) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() || req.PlanValue.IsNull() || req.PlanValue.IsUnknown() {
		return
	}
	if s.same(req.PlanValue.ValueString(), req.StateValue.ValueString()) {
		resp.PlanValue = req.StateValue
	}
}

var sameTrimmed = sameMeaning{same: func(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) },
	what: "the state's text while it differs only in leading or trailing white space"}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// orgID: an organisation's id from its id or its handle, for the routes that take the id alone in a body (POST
// /v1/agents). An id passes through; a handle is looked up among the key's organisations (GET /v1/orgs).
func (c *Client) orgID(ctx context.Context, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if uuidRe.MatchString(ref) {
		return ref, nil
	}
	var out struct {
		Organizations []struct {
			OrgID  string `json:"org_id"`
			Handle string `json:"handle"`
		} `json:"organizations"`
	}
	if err := c.Do(ctx, "GET", "/v1/orgs", nil, nil, &out); err != nil {
		return "", err
	}
	for _, o := range out.Organizations {
		if o.OrgID != "" && (strings.EqualFold(o.Handle, ref) || strings.EqualFold(o.OrgID, ref)) {
			return o.OrgID, nil
		}
	}
	return "", fmt.Errorf("this key is in no organisation with the handle %q (lhbox org list shows them)", ref)
}
