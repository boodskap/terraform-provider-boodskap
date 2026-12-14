// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/float64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/boodskap/terraform-provider-boodskap/internal/client"
)

// Every resource is described once, as a spec: where it lives in the API and what
// its fields are. One engine (this file) does create, read, update, delete and
// import for all of them, so each behaves the same way.

type kind int

const (
	kText kind = iota
	kBool
	kNumber
	kWhole
	kWords // a set of strings
	kJSON  // JSON kept as text, compared by meaning
)

type field struct {
	tf   string // the attribute's name
	api  string // where it is in the API's JSON ("filter.kind" is inside "filter")
	read string // where it is read from, when that differs from api
	kind kind
	desc string

	required  bool // must be said
	computed  bool // may be said; the API fills it in when it is not
	readOnly  bool // only the API says it
	sensitive bool
	replace   bool // changing it makes a new one
	keep      bool // does not change once known (an id, a token)

	onCreate bool   // sent when it is made
	onUpdate bool   // sent when it changed
	clear    bool   // sent as null when it is taken away
	via      string // set by its own route after the write: POST .../<via>
	once     bool   // said by the API only when it is made, never read again
	silent   bool   // never said by the API at all (a secret's value)
}

type spec struct {
	name string // boodskap_<name>
	desc string
	coll string // "/things"; "" is the Space itself
	id   string // the API's field that names one: "id", "name", "userId"

	fields []field

	single     bool   // the Space's settings: adopted, never deleted
	readByList bool   // there is no route for one: it is found in the list
	nameField  string // import by this field as well as by id ("" is by id only)
	dryRun     bool   // DELETE takes ?dry_run=true
}

const etagDesc = "The version the API last gave (its ETag). An update sends it as If-Match, so a change made somewhere else since the last plan is refused and never overwritten."

type generic struct {
	spec   spec
	client *client.Client
}

var (
	_ resource.Resource                = (*generic)(nil)
	_ resource.ResourceWithConfigure   = (*generic)(nil)
	_ resource.ResourceWithImportState = (*generic)(nil)
	_ resource.ResourceWithModifyPlan  = (*generic)(nil)
)

func (g *generic) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + g.spec.name
}

func (g *generic) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attributes := map[string]schema.Attribute{
		"etag": schema.StringAttribute{Computed: true, Description: etagDesc},
	}
	hasID := false
	for _, f := range g.spec.fields {
		if f.tf == "id" {
			hasID = true
		}
		attributes[f.tf] = attributeOf(f)
	}
	if !hasID {
		attributes["id"] = schema.StringAttribute{
			Computed:      true,
			Description:   "What the API calls it.",
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		}
	}
	resp.Schema = schema.Schema{Description: g.spec.desc, Attributes: attributes}
}

func attributeOf(f field) schema.Attribute {
	required := f.required
	optional := !f.required && !f.readOnly
	computed := f.computed || f.readOnly
	switch f.kind {
	case kBool:
		var mods []planmodifier.Bool
		if f.replace {
			mods = append(mods, boolplanmodifier.RequiresReplace())
		}
		if f.keep {
			mods = append(mods, boolplanmodifier.UseStateForUnknown())
		}
		return schema.BoolAttribute{Description: f.desc, Required: required, Optional: optional, Computed: computed, Sensitive: f.sensitive, PlanModifiers: mods}
	case kNumber:
		var mods []planmodifier.Float64
		if f.replace {
			mods = append(mods, float64planmodifier.RequiresReplace())
		}
		if f.keep {
			mods = append(mods, float64planmodifier.UseStateForUnknown())
		}
		return schema.Float64Attribute{Description: f.desc, Required: required, Optional: optional, Computed: computed, Sensitive: f.sensitive, PlanModifiers: mods}
	case kWhole:
		var mods []planmodifier.Int64
		if f.replace {
			mods = append(mods, int64planmodifier.RequiresReplace())
		}
		if f.keep {
			mods = append(mods, int64planmodifier.UseStateForUnknown())
		}
		return schema.Int64Attribute{Description: f.desc, Required: required, Optional: optional, Computed: computed, Sensitive: f.sensitive, PlanModifiers: mods}
	case kWords:
		var mods []planmodifier.Set
		if f.replace {
			mods = append(mods, setplanmodifier.RequiresReplace())
		}
		if f.keep {
			mods = append(mods, setplanmodifier.UseStateForUnknown())
		}
		return schema.SetAttribute{ElementType: types.StringType, Description: f.desc, Required: required, Optional: optional, Computed: computed, Sensitive: f.sensitive, PlanModifiers: mods}
	case kJSON:
		mods := []planmodifier.String{byMeaning{}}
		if f.replace {
			mods = append(mods, stringplanmodifier.RequiresReplace())
		}
		return schema.StringAttribute{
			Description: f.desc + " JSON, written with jsonencode(...): compared by what it means, not by how it is written.",
			Required:    required, Optional: optional, Computed: computed, Sensitive: f.sensitive,
			PlanModifiers: mods,
			Validators:    []validator.String{jsonValid{}},
		}
	default:
		var mods []planmodifier.String
		if f.replace {
			mods = append(mods, stringplanmodifier.RequiresReplace())
		}
		if f.keep {
			mods = append(mods, stringplanmodifier.UseStateForUnknown())
		}
		return schema.StringAttribute{Description: f.desc, Required: required, Optional: optional, Computed: computed, Sensitive: f.sensitive, PlanModifiers: mods}
	}
}

func (g *generic) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("The provider is not set up", "This is a mistake in the provider.")
		return
	}
	g.client = c
}

// ---- values in and out -------------------------------------------------------

// getter is a plan, a state or a configuration.
type getter interface {
	GetAttribute(ctx context.Context, path path.Path, target interface{}) diag.Diagnostics
}

// keeper is a resource's private state: what the provider remembers and nobody sees.
type keeper interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

// valueOf reads a field from a plan or a state.
func valueOf(ctx context.Context, from getter, f field, diags *diag.Diagnostics) attr.Value {
	at := path.Root(f.tf)
	switch f.kind {
	case kBool:
		var v types.Bool
		diags.Append(from.GetAttribute(ctx, at, &v)...)
		return v
	case kNumber:
		var v types.Float64
		diags.Append(from.GetAttribute(ctx, at, &v)...)
		return v
	case kWhole:
		var v types.Int64
		diags.Append(from.GetAttribute(ctx, at, &v)...)
		return v
	case kWords:
		var v types.Set
		diags.Append(from.GetAttribute(ctx, at, &v)...)
		return v
	default:
		var v types.String
		diags.Append(from.GetAttribute(ctx, at, &v)...)
		return v
	}
}

func textOf(ctx context.Context, from getter, name string, diags *diag.Diagnostics) types.String {
	var v types.String
	diags.Append(from.GetAttribute(ctx, path.Root(name), &v)...)
	return v
}

// said is true for a value that is there: neither null nor unknown.
func said(v attr.Value) bool { return v != nil && !v.IsNull() && !v.IsUnknown() }

// toAPI turns a value that is said into what goes into a request's JSON.
func toAPI(ctx context.Context, f field, v attr.Value, diags *diag.Diagnostics) any {
	switch value := v.(type) {
	case types.Bool:
		return value.ValueBool()
	case types.Float64:
		return value.ValueFloat64()
	case types.Int64:
		return value.ValueInt64()
	case types.Set:
		words := []string{}
		diags.Append(value.ElementsAs(ctx, &words, false)...)
		return words
	case types.String:
		if f.kind == kJSON {
			parsed, err := parseJSON(value.ValueString())
			if err != nil {
				diags.AddAttributeError(path.Root(f.tf), "Not JSON", err.Error())
			}
			return parsed
		}
		return value.ValueString()
	}
	return nil
}

// dig finds a place like "filter.kind" in the API's JSON. ok is false when it is not there.
func dig(object map[string]any, place string) (any, bool) {
	var at any = object
	for _, part := range strings.Split(place, ".") {
		inside, isObject := at.(map[string]any)
		if !isObject {
			return nil, false
		}
		next, there := inside[part]
		if !there {
			return nil, false
		}
		at = next
	}
	return at, true
}

// put writes a value at a place like "filter.kind", making the objects on the way.
func put(object map[string]any, place string, value any) {
	parts := strings.Split(place, ".")
	for _, part := range parts[:len(parts)-1] {
		inside, ok := object[part].(map[string]any)
		if !ok {
			inside = map[string]any{}
			object[part] = inside
		}
		object = inside
	}
	object[parts[len(parts)-1]] = value
}

// fromAPI turns what the API said for a field into a value. What is not there is null.
func fromAPI(ctx context.Context, f field, object map[string]any, diags *diag.Diagnostics) attr.Value {
	place := f.read
	if place == "" {
		place = f.api
	}
	raw, _ := dig(object, place)
	switch f.kind {
	case kBool:
		if b, ok := raw.(bool); ok {
			return types.BoolValue(b)
		}
		return types.BoolNull()
	case kNumber:
		if n, ok := raw.(float64); ok {
			return types.Float64Value(n)
		}
		return types.Float64Null()
	case kWhole:
		if n, ok := raw.(float64); ok {
			return types.Int64Value(int64(n))
		}
		return types.Int64Null()
	case kWords:
		list, ok := raw.([]any)
		if !ok {
			return types.SetNull(types.StringType)
		}
		words := make([]attr.Value, 0, len(list))
		for _, item := range list {
			if word, isText := item.(string); isText {
				words = append(words, types.StringValue(word))
			}
		}
		set, d := types.SetValue(types.StringType, words)
		diags.Append(d...)
		return set
	case kJSON:
		if raw == nil {
			return types.StringNull()
		}
		return types.StringValue(canonical(raw))
	default:
		if s, ok := raw.(string); ok {
			return types.StringValue(s)
		}
		return types.StringNull()
	}
}

// group is the object a field is inside: "filter" for "filter.kind", "" for "name".
func group(f field) string {
	if i := strings.LastIndex(f.api, "."); i >= 0 {
		return f.api[:i]
	}
	return ""
}

// ---- the calls ---------------------------------------------------------------

func (g *generic) one(id string) string {
	if g.spec.single {
		return ""
	}
	return g.spec.coll + "/" + url.PathEscape(id)
}

// fetch reads one. A nil answer with no error: it is not there.
func (g *generic) fetch(ctx context.Context, id string) (*client.Answer, error) {
	if g.spec.readByList {
		items, err := g.client.List(ctx, g.spec.coll, nil)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item[g.spec.id] == id {
				return &client.Answer{Object: item}, nil
			}
		}
		return nil, nil
	}
	answer, err := g.client.Do(ctx, client.Request{Method: http.MethodGet, Path: g.one(id)})
	if client.IsNotFound(err) {
		return nil, nil
	}
	return answer, err
}

func (g *generic) idOf(object map[string]any) string {
	if g.spec.single {
		return g.client.Space()
	}
	id, _ := object[g.spec.id].(string)
	return id
}

// problem says an error of the API as a diagnostic.
func problem(diags *diag.Diagnostics, doing string, err error) {
	detail := err.Error()
	if client.IsStale(err) {
		detail = "It was changed somewhere else since the last plan (the API refused the If-Match). Nothing was overwritten. Run plan again to see the change, then apply."
	}
	var p *client.Problem
	if errors.As(err, &p) && p.RequestID != "" {
		detail += "\n\nRequest id: " + p.RequestID
	}
	diags.AddError(doing, detail)
}

// body collects the fields to send. pick says which fields; a field that is said goes
// as its value, one that was taken away as null when it may be cleared.
func (g *generic) body(ctx context.Context, plan getter, pick func(field) bool, clearing bool, diags *diag.Diagnostics) map[string]any {
	body := map[string]any{}
	groups := map[string]bool{}
	for _, f := range g.spec.fields {
		if !pick(f) {
			continue
		}
		if in := group(f); in != "" {
			groups[in] = true
			continue
		}
		v := valueOf(ctx, plan, f, diags)
		if said(v) {
			body[f.api] = toAPI(ctx, f, v, diags)
		} else if clearing && f.clear && v.IsNull() {
			body[f.api] = nil
		}
	}
	// An object like "filter" or "place" is sent whole, from all of its fields.
	for in := range groups {
		object := map[string]any{}
		clear := false
		for _, f := range g.spec.fields {
			if group(f) != in {
				continue
			}
			clear = clear || f.clear
			if v := valueOf(ctx, plan, f, diags); said(v) {
				object[f.api[len(in)+1:]] = toAPI(ctx, f, v, diags)
			}
		}
		switch {
		case len(object) > 0 || !clear:
			put(body, in, object)
		case clearing:
			put(body, in, nil)
		}
	}
	return body
}

// settle writes what the API said into the state after a create or an update.
// What the plan already said stays as it was written; only what was not known is filled in.
func (g *generic) settle(ctx context.Context, plan getter, state settable, private keeper, answer *client.Answer, diags *diag.Diagnostics) {
	object := answer.Object
	diags.Append(state.SetAttribute(ctx, path.Root("id"), types.StringValue(g.idOf(object)))...)
	diags.Append(state.SetAttribute(ctx, path.Root("etag"), etagValue(answer.ETag))...)
	for _, f := range g.spec.fields {
		if f.tf == "id" {
			continue
		}
		planned := valueOf(ctx, plan, f, diags)
		if f.kind == kJSON {
			// What the API holds now is remembered, so a later read can tell a change made elsewhere
			// from the API only filling in what was left out.
			if raw, there := dig(object, f.api); there && raw != nil {
				diags.Append(private.SetKey(ctx, "applied."+f.tf, []byte(canonical(raw)))...)
			}
		}
		if !planned.IsUnknown() {
			continue
		}
		if f.silent {
			diags.Append(state.SetAttribute(ctx, path.Root(f.tf), types.StringNull())...)
			continue
		}
		diags.Append(state.SetAttribute(ctx, path.Root(f.tf), fromAPI(ctx, f, object, diags))...)
	}
}

type settable interface {
	SetAttribute(ctx context.Context, path path.Path, val interface{}) diag.Diagnostics
}

func etagValue(tag string) types.String {
	if tag == "" {
		return types.StringNull()
	}
	return types.StringValue(tag)
}

// after does what has a route of its own (publishing a Page), when the plan says another thing than the API has.
func (g *generic) after(ctx context.Context, plan getter, id string, answer *client.Answer, diags *diag.Diagnostics) *client.Answer {
	for _, f := range g.spec.fields {
		if f.via == "" {
			continue
		}
		wanted := valueOf(ctx, plan, f, diags)
		if !said(wanted) {
			continue
		}
		if wanted.Equal(fromAPI(ctx, f, answer.Object, diags)) {
			continue
		}
		next, err := g.client.Do(ctx, client.Request{Method: http.MethodPost, Path: g.one(id) + "/" + f.via, Body: map[string]any{f.api: toAPI(ctx, f, wanted, diags)}})
		if err != nil {
			problem(diags, "The API refused: "+f.tf, err)
			return answer
		}
		if next.ETag == "" {
			next.ETag = answer.ETag
		}
		answer = next
	}
	return answer
}

func (g *generic) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var answer *client.Answer
	var err error
	if g.spec.single {
		// The Space is there already: it is adopted, and what the configuration says is set.
		answer, err = g.client.Do(ctx, client.Request{Method: http.MethodGet, Path: ""})
		if err == nil {
			body := g.body(ctx, req.Plan, func(f field) bool { return f.onUpdate }, false, &resp.Diagnostics)
			if resp.Diagnostics.HasError() {
				return
			}
			if len(body) > 0 {
				answer, err = g.client.Do(ctx, client.Request{Method: http.MethodPatch, Path: "", Body: body, IfMatch: answer.ETag})
			}
		}
	} else {
		body := g.body(ctx, req.Plan, func(f field) bool { return f.onCreate }, false, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		answer, err = g.client.Do(ctx, client.Request{Method: http.MethodPost, Path: g.spec.coll, Body: body})
	}
	if err != nil {
		problem(&resp.Diagnostics, "The API refused to make this", err)
		return
	}
	id := g.idOf(answer.Object)

	// From here on it exists: the state says so even when a later step fails.
	resp.State.Raw = req.Plan.Raw
	made := answer

	if !g.spec.single {
		// What the create route does not take is set straight after, by the update route.
		rest := g.body(ctx, req.Plan, func(f field) bool { return f.onUpdate && !f.onCreate }, false, &resp.Diagnostics)
		if len(rest) > 0 && !resp.Diagnostics.HasError() {
			next, patchErr := g.client.Do(ctx, client.Request{Method: http.MethodPatch, Path: g.one(id), Body: rest, IfMatch: answer.ETag})
			if patchErr != nil {
				problem(&resp.Diagnostics, "It was made, but the API refused the rest of it", patchErr)
			} else {
				answer = merged(made, next)
			}
		}
	}
	if !resp.Diagnostics.HasError() {
		answer = merged(made, g.after(ctx, req.Plan, id, answer, &resp.Diagnostics))
	}
	g.settle(ctx, req.Plan, &resp.State, resp.Private, answer, &resp.Diagnostics)
}

// merged keeps what only the create route says (a token, a key's secret) beside a later answer.
func merged(made, later *client.Answer) *client.Answer {
	if made == later {
		return later
	}
	object := map[string]any{}
	for k, v := range made.Object {
		object[k] = v
	}
	for k, v := range later.Object {
		object[k] = v
	}
	return &client.Answer{Object: object, ETag: later.ETag}
}

func (g *generic) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	id := textOf(ctx, req.State, "id", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	answer, err := g.fetch(ctx, id.ValueString())
	if err != nil {
		problem(&resp.Diagnostics, "The API could not be read", err)
		return
	}
	if answer == nil {
		// It is gone: the next plan makes it again.
		resp.State.RemoveResource(ctx)
		return
	}
	object := answer.Object
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("etag"), etagValue(answer.ETag))...)
	for _, f := range g.spec.fields {
		if f.tf == "id" || f.once || f.silent {
			continue
		}
		now := fromAPI(ctx, f, object, &resp.Diagnostics)
		had := valueOf(ctx, req.State, f, &resp.Diagnostics)
		switch f.kind {
		case kJSON:
			text, isText := now.(types.String)
			was, _ := had.(types.String)
			if isText && said(text) && said(was) {
				applied, d := req.Private.GetKey(ctx, "applied."+f.tf)
				resp.Diagnostics.Append(d...)
				// As it was left by the last apply, or the same by meaning: the text in the state stays.
				if string(applied) == text.ValueString() || sameMeaning(was.ValueString(), text.ValueString()) {
					continue
				}
				// Changed somewhere else. The state says what is there now, so the plan shows it.
				resp.Diagnostics.Append(resp.Private.SetKey(ctx, "applied."+f.tf, []byte(text.ValueString()))...)
			}
		case kWords:
			// No words and an empty list are the same thing.
			if set, isSet := now.(types.Set); isSet && (set.IsNull() || len(set.Elements()) == 0) {
				if old, wasSet := had.(types.Set); wasSet && (old.IsNull() || len(old.Elements()) == 0) {
					continue
				}
			}
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(f.tf), now)...)
	}
}

func (g *generic) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	id := textOf(ctx, req.State, "id", &resp.Diagnostics).ValueString()
	etag := textOf(ctx, req.State, "etag", &resp.Diagnostics).ValueString()

	// Only what changed is sent; an object like "filter" goes whole when any of it changed.
	changed := map[string]bool{}
	for _, f := range g.spec.fields {
		if !f.onUpdate {
			continue
		}
		planned := valueOf(ctx, req.Plan, f, &resp.Diagnostics)
		if planned.IsUnknown() || planned.Equal(valueOf(ctx, req.State, f, &resp.Diagnostics)) {
			continue
		}
		changed[f.tf] = true
		if in := group(f); in != "" {
			changed["in:"+in] = true
		}
	}
	body := g.body(ctx, req.Plan, func(f field) bool {
		return f.onUpdate && (changed[f.tf] || (group(f) != "" && changed["in:"+group(f)]))
	}, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	var answer *client.Answer
	var err error
	if len(body) > 0 {
		answer, err = g.client.Do(ctx, client.Request{Method: http.MethodPatch, Path: g.one(id), Body: body, IfMatch: etag})
		if client.IsNotFound(err) {
			resp.Diagnostics.AddError("It is gone", "The API no longer has this. Run plan again: it will be made anew.")
			return
		}
	} else {
		answer, err = g.fetch(ctx, id)
		if err == nil && answer == nil {
			resp.Diagnostics.AddError("It is gone", "The API no longer has this. Run plan again: it will be made anew.")
			return
		}
	}
	if err != nil {
		problem(&resp.Diagnostics, "The API refused the change", err)
		return
	}
	if answer.ETag == "" && !g.spec.readByList {
		// A route that answers without a version: read it, so the next update has one.
		if again, readErr := g.fetch(ctx, id); readErr == nil && again != nil {
			answer = again
		}
	}
	answer = g.after(ctx, req.Plan, id, answer, &resp.Diagnostics)

	resp.State.Raw = req.Plan.Raw
	g.settle(ctx, req.Plan, &resp.State, resp.Private, answer, &resp.Diagnostics)
}

func (g *generic) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if g.spec.single {
		// A Space's settings are left as they are: destroy only forgets them.
		return
	}
	id := textOf(ctx, req.State, "id", &resp.Diagnostics).ValueString()
	_, err := g.client.Do(ctx, client.Request{Method: http.MethodDelete, Path: g.one(id)})
	if err != nil && !client.IsNotFound(err) {
		problem(&resp.Diagnostics, "The API refused to delete this", err)
	}
}

// ModifyPlan asks the API, for a planned delete, whether it would take it (?dry_run=true),
// so a refusal is read in the plan and not met half-way through an apply.
func (g *generic) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if !req.Plan.Raw.IsNull() && !req.State.Raw.IsNull() {
		g.settlePlan(ctx, req, resp)
		return
	}
	if g.client == nil || !g.spec.dryRun || !req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	id := textOf(ctx, req.State, "id", &resp.Diagnostics)
	if !said(id) {
		return
	}
	_, err := g.client.Do(ctx, client.Request{Method: http.MethodDelete, Path: g.one(id.ValueString()), Query: url.Values{"dry_run": {"true"}}})
	if err == nil || client.IsNotFound(err) {
		return
	}
	// A warning, not an error: something else in the same plan may be what is in the way, and it goes first.
	resp.Diagnostics.AddWarning("The API would refuse to delete this as things are now", err.Error())
}

// settlePlan makes a plan that changes nothing an empty plan. The framework marks every
// value the API fills in as "known after apply" as soon as the configuration's text differs
// from the state's, before JSON is compared by meaning; when nothing that is sent differs,
// the plan is the state.
func (g *generic) settlePlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	for _, f := range g.spec.fields {
		if f.readOnly {
			continue
		}
		planned := valueOf(ctx, req.Plan, f, &resp.Diagnostics)
		if planned.IsUnknown() {
			if configured := valueOf(ctx, req.Config, f, &resp.Diagnostics); configured.IsNull() {
				continue // not said: the API's own value, which stays
			}
			return
		}
		if !planned.Equal(valueOf(ctx, req.State, f, &resp.Diagnostics)) {
			return
		}
	}
	if !resp.Diagnostics.HasError() {
		resp.Plan.Raw = req.State.Raw
	}
}

var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ImportState takes an id, or a name where the spec has one.
func (g *generic) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := req.ID
	switch {
	case g.spec.single:
		id = g.client.Space()
	case g.spec.nameField != "" && g.spec.nameField != g.spec.id && !uuidShape.MatchString(id):
		items, err := g.client.List(ctx, g.spec.coll, nil)
		if err != nil {
			problem(&resp.Diagnostics, "The API could not be read", err)
			return
		}
		var found []string
		for _, item := range items {
			if item[g.spec.nameField] == req.ID {
				if itemID, ok := item[g.spec.id].(string); ok {
					found = append(found, itemID)
				}
			}
		}
		if len(found) != 1 {
			resp.Diagnostics.AddError("Not found by that name", fmt.Sprintf("%d have the name %q. Import it by its id.", len(found), req.ID))
			return
		}
		id = found[0]
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), types.StringValue(id))...)
	// A field that names it (a Thing's name is its id) is set too, so the read that follows has it.
	for _, f := range g.spec.fields {
		if f.api == g.spec.id && f.tf != "id" && !g.spec.single {
			resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(f.tf), types.StringValue(id))...)
		}
	}
}
