// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

// A Board's layout, a Rule and a Page's sections are kept as JSON text. Two texts
// are the same when they mean the same: the order of an object's names, white space
// and how a number is written (1, 1.0, 1e0) do not count. The order of a list does.

// parseJSON reads one JSON value and nothing after it.
func parseJSON(text string) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("this is not JSON: %s", err.Error())
	}
	var more any
	if err := decoder.Decode(&more); err != io.EOF {
		return nil, fmt.Errorf("this is more than one JSON value")
	}
	return value, nil
}

// canonical writes a JSON value in its one way: names sorted, no white space.
func canonical(value any) string {
	// encoding/json sorts the names of a map; a float64 is written in one way.
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return string(bytes.TrimSpace(out.Bytes()))
}

// canonicalText is canonical for a text; ok is false when the text is not JSON.
func canonicalText(text string) (string, bool) {
	value, err := parseJSON(text)
	if err != nil {
		return "", false
	}
	return canonical(value), true
}

// sameMeaning says whether two JSON texts mean the same. A text that is not JSON means only itself.
func sameMeaning(a, b string) bool {
	if a == b {
		return true
	}
	ca, okA := canonicalText(a)
	cb, okB := canonicalText(b)
	return okA && okB && ca == cb
}

// jsonValid refuses a text that is not JSON when the configuration is checked.
type jsonValid struct{}

func (jsonValid) Description(context.Context) string         { return "must be JSON" }
func (jsonValid) MarkdownDescription(context.Context) string { return "must be JSON" }
func (jsonValid) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := parseJSON(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Not JSON", err.Error()+". Write it with jsonencode({...}).")
	}
}

// byMeaning keeps what is in the state when the configuration means the same,
// so writing the same JSON another way is no change.
type byMeaning struct{}

func (byMeaning) Description(context.Context) string {
	return "JSON is compared by what it means, not by how it is written."
}
func (m byMeaning) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }
func (byMeaning) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() || req.ConfigValue.IsUnknown() {
		return
	}
	if req.ConfigValue.IsNull() {
		// Nothing is said: what the API has stays.
		resp.PlanValue = req.StateValue
		return
	}
	if sameMeaning(req.ConfigValue.ValueString(), req.StateValue.ValueString()) {
		resp.PlanValue = req.StateValue
	}
}
