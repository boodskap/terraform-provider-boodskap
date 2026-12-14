// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestJSONIsComparedByMeaning(t *testing.T) {
	rows := []struct {
		name string
		a, b string
		same bool
	}{
		{"the same text", `{"a":1}`, `{"a":1}`, true},
		{"white space", `{"a":1,"b":[1,2]}`, "{\n  \"a\": 1,\n  \"b\": [ 1, 2 ]\n}", true},
		{"the order of names", `{"a":1,"b":{"x":true,"y":null}}`, `{"b":{"y":null,"x":true},"a":1}`, true},
		{"how a number is written", `{"a":1,"b":2.50,"c":1e2}`, `{"a":1.0,"b":2.5,"c":100}`, true},
		{"how a text is escaped", `{"a":"café <b>"}`, `{"a":"café <b>"}`, true},
		{"the order of a list counts", `{"blocks":[{"id":"a"},{"id":"b"}]}`, `{"blocks":[{"id":"b"},{"id":"a"}]}`, false},
		{"another value", `{"a":1}`, `{"a":2}`, false},
		{"one name more", `{"a":1}`, `{"a":1,"b":null}`, false},
		{"a number is not its text", `{"a":1}`, `{"a":"1"}`, false},
		{"null is not left out", `{"a":null}`, `{}`, false},
		{"deep inside", `{"when":[{"kind":"signal","value":30}],"then":[{"do":"alert"}]}`, `{"then":[{"do":"alert"}],"when":[{"value":30.0,"kind":"signal"}]}`, true},
		{"not JSON means only itself", `{not json`, `{not json`, true},
		{"not JSON against JSON", `{not json`, `{}`, false},
		{"two values are not one", `{} {}`, `{}`, false},
	}
	for _, row := range rows {
		if got := sameMeaning(row.a, row.b); got != row.same {
			t.Errorf("%s: sameMeaning(%s, %s) = %v", row.name, row.a, row.b, got)
		}
		if got := sameMeaning(row.b, row.a); got != row.same {
			t.Errorf("%s, the other way round: %v", row.name, got)
		}
	}
}

func TestCanonicalIsOneWayOfWriting(t *testing.T) {
	got, ok := canonicalText("{ \"b\" : [ 1.0, {\"z\":null, \"y\":\"<a&b>\"} ],\n \"a\" : true }")
	if !ok || got != `{"a":true,"b":[1,{"y":"<a&b>","z":null}]}` {
		t.Fatalf("canonical: %s", got)
	}
	if _, ok := canonicalText("nope"); ok {
		t.Fatal("what is not JSON has no canonical text")
	}
}

func TestThePlanKeepsTheStateWhenTheMeaningIsTheSame(t *testing.T) {
	plan := func(config, state types.String) types.String {
		resp := &planmodifier.StringResponse{PlanValue: config}
		byMeaning{}.PlanModifyString(context.Background(), planmodifier.StringRequest{ConfigValue: config, StateValue: state, PlanValue: config}, resp)
		return resp.PlanValue
	}
	state := types.StringValue(`{"blocks":[{"id":"a","kind":"note"}]}`)
	if got := plan(types.StringValue("{ \"blocks\": [ {\"kind\":\"note\", \"id\":\"a\"} ] }"), state); !got.Equal(state) {
		t.Fatalf("written another way is a change: %s", got)
	}
	changed := types.StringValue(`{"blocks":[]}`)
	if got := plan(changed, state); !got.Equal(changed) {
		t.Fatalf("another meaning is not a change: %s", got)
	}
	if got := plan(types.StringNull(), state); !got.Equal(state) {
		t.Fatalf("nothing said: what is there stays, got %s", got)
	}
	if got := plan(changed, types.StringNull()); !got.Equal(changed) {
		t.Fatalf("a new one takes the configuration: %s", got)
	}
}

func TestDigAndPut(t *testing.T) {
	object := map[string]any{}
	put(object, "name", "G")
	put(object, "filter.kind", "k")
	put(object, "filter.tags", []string{"a"})
	if canonical(object) != `{"filter":{"kind":"k","tags":["a"]},"name":"G"}` {
		t.Fatalf("put: %s", canonical(object))
	}
	if v, ok := dig(map[string]any{"place": map[string]any{"lat": 1.5}}, "place.lat"); !ok || v != 1.5 {
		t.Fatalf("dig: %v %v", v, ok)
	}
	if _, ok := dig(map[string]any{"place": nil}, "place.lat"); ok {
		t.Fatal("nothing is inside null")
	}
}

func TestEverySpecIsWhole(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range specs() {
		if seen[s.name] {
			t.Errorf("%s is there twice", s.name)
		}
		seen[s.name] = true
		if !s.single && (s.coll == "" || s.id == "") {
			t.Errorf("%s has no place in the API", s.name)
		}
		if s.desc == "" {
			t.Errorf("%s has no description", s.name)
		}
		for _, f := range s.fields {
			if f.desc == "" {
				t.Errorf("%s.%s has no description", s.name, f.tf)
			}
			if f.silent && !f.sensitive && f.tf != "from_thing" {
				t.Errorf("%s.%s is never read and not sensitive", s.name, f.tf)
			}
			if f.readOnly && (f.onCreate || f.onUpdate || f.required) {
				t.Errorf("%s.%s is the API's to say and is sent", s.name, f.tf)
			}
			if !f.readOnly && !f.onCreate && !f.onUpdate && f.via == "" {
				t.Errorf("%s.%s is never sent", s.name, f.tf)
			}
		}
	}
	for _, name := range []string{"space_settings", "thing", "thing_kind", "thing_group", "board", "rule", "zone", "calculated_signal", "page", "secret", "api_key", "member"} {
		if !seen[name] {
			t.Errorf("no resource %s", name)
		}
	}
}

// files gives every file of the provider that a person reads: sources, the README, examples, the release file.
func files(t *testing.T) map[string]string {
	t.Helper()
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	found := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if name == ".git" || name == "dist" || name == ".terraform" {
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(name) {
		case ".go", ".md", ".tf", ".yml", ".yaml", ".mod", ".json", ".hcl":
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			found[strings.TrimPrefix(path, root+string(filepath.Separator))] = string(raw)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) < 8 {
		t.Fatalf("only %d files found", len(found))
	}
	return found
}

func TestNoHostNameAnywhere(t *testing.T) {
	// Written in two halves, so this file does not hold what it looks for.
	hosts := regexp.MustCompile(`(?i)boodskap\.` + `(ai|io)\b`)
	for name, text := range files(t) {
		if at := hosts.FindString(text); at != "" {
			t.Errorf("%s names a host: %s", name, at)
		}
	}
}

func TestOnlyTheSixNouns(t *testing.T) {
	words := regexp.MustCompile(`(?i)\b(dev` + `ices?|ten` + `ants?|tele` + `metry|dash` + `boards?)\b`)
	for name, text := range files(t) {
		if name == "go.mod" {
			continue
		}
		if at := words.FindString(text); at != "" {
			t.Errorf("%s says %q", name, at)
		}
	}
}

func TestTheLicenceIsApache(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	raw, err := os.ReadFile(filepath.Join(root, "LICENSE"))
	if err != nil || !strings.Contains(string(raw), "Apache License") || !strings.Contains(string(raw), "Version 2.0") {
		t.Fatalf("LICENSE is not Apache-2.0: %v", err)
	}
}
