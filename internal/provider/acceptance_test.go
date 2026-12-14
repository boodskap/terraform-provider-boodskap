// SPDX-License-Identifier: Apache-2.0

package provider

// The acceptance tests: the real `tofu` binary drives the built provider against the
// repository's own API (apps/simulator/dist/sdk-server.js, started here).
//
// They are skipped, and say so, when `tofu` (or the binary named in BOODSKAP_TF_BIN),
// `node` or the built test server is missing.

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type stack struct {
	api    string // the API's address
	space  string // the Space's key
	reader string // a person's bearer for the Space: "the app"
	key    string // an API key of the Space, as the provider is given
	tofu   string // the tofu (or terraform) binary
	cli    string // the CLI configuration that points at the built provider

	server *exec.Cmd
	stdin  io.WriteCloser
	tmp    string
}

var (
	theStack  *stack
	stackOnce sync.Once
	stackSkip string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if theStack != nil {
		if theStack.stdin != nil {
			_ = theStack.stdin.Close() // closing its stdin stops the server
			done := make(chan struct{})
			go func() { _ = theStack.server.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				_ = theStack.server.Process.Kill()
			}
		}
		_ = os.RemoveAll(theStack.tmp)
	}
	os.Exit(code)
}

// repoRoot walks up to the folder that holds the built test server.
func repoRoot() (string, bool) {
	dir, err := os.Getwd()
	if err != nil {
		return "", false
	}
	for range 8 {
		if _, err := os.Stat(filepath.Join(dir, "apps", "simulator", "dist", "sdk-server.js")); err == nil {
			return dir, true
		}
		dir = filepath.Dir(dir)
	}
	return "", false
}

func start() (*stack, string) {
	s := &stack{}
	s.tofu = os.Getenv("BOODSKAP_TF_BIN")
	if s.tofu == "" {
		found, err := exec.LookPath("tofu")
		if err != nil {
			return nil, "tofu is not installed (or name a binary in BOODSKAP_TF_BIN): the acceptance tests did NOT run"
		}
		s.tofu = found
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return nil, "node is not installed: the acceptance tests did NOT run"
	}
	root, ok := repoRoot()
	if !ok {
		return nil, "apps/simulator/dist/sdk-server.js is not built (pnpm build): the acceptance tests did NOT run"
	}
	s.tmp, err = os.MkdirTemp("", "boodskap-tf-")
	if err != nil {
		return nil, err.Error()
	}

	// The provider, built as a release would build it.
	module, _ := filepath.Abs(filepath.Join("..", ".."))
	build := exec.Command("go", "build", "-o", filepath.Join(s.tmp, "bin", "terraform-provider-boodskap"), ".")
	build.Dir = module
	if out, err := build.CombinedOutput(); err != nil {
		panic("the provider does not build: " + string(out))
	}
	s.cli = filepath.Join(s.tmp, "cli.tfrc")
	config := fmt.Sprintf("provider_installation {\n  dev_overrides {\n    \"boodskap/boodskap\" = %q\n  }\n  direct {}\n}\n", filepath.Join(s.tmp, "bin"))
	if err := os.WriteFile(s.cli, []byte(config), 0o600); err != nil {
		panic(err)
	}

	// The real API on a real port.
	s.server = exec.Command(node, "apps/simulator/dist/sdk-server.js")
	s.server.Dir = root
	s.server.Stderr = io.Discard
	s.stdin, _ = s.server.StdinPipe()
	out, _ := s.server.StdoutPipe()
	if err := s.server.Start(); err != nil {
		panic(err)
	}
	theStack = s
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(out)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		sent := false
		for scanner.Scan() {
			if line := scanner.Text(); !sent && strings.HasPrefix(line, "READY ") {
				ready <- strings.TrimPrefix(line, "READY ")
				sent = true
			}
		}
		if !sent {
			ready <- ""
		}
	}()
	var line string
	select {
	case line = <-ready:
	case <-time.After(120 * time.Second):
	}
	if line == "" {
		panic("the test server did not start (are the data services up? pnpm data:up)")
	}
	var info struct{ API, Address, Reader string }
	if err := json.Unmarshal([]byte(line), &info); err != nil {
		panic(err)
	}
	s.api, s.reader = info.API, info.Reader
	s.space = info.Address[strings.LastIndex(info.Address, "/")+1:]

	// An API key of the Space, as a person would give the provider.
	status, made := s.call("POST", "/keys", map[string]any{"name": "provider tests", "scopes": []string{
		"space:read", "space:write", "things:read", "things:write", "boards:read", "boards:write", "pages:read", "pages:write",
		"rules:read", "rules:write", "members:read", "members:write", "keys:read", "keys:write", "secrets:read", "secrets:write",
	}}, nil)
	if status != 201 {
		panic(fmt.Sprintf("no API key: %d %v", status, made))
	}
	s.key, _ = made["secret"].(string)
	return s, ""
}

// need gives the running stack, or skips the test and says why.
func need(t *testing.T) *stack {
	t.Helper()
	stackOnce.Do(func() {
		s, skip := start()
		if s != nil {
			theStack = s
		}
		stackSkip = skip
	})
	if stackSkip != "" {
		t.Skip(stackSkip)
	}
	return theStack
}

// call is the app: a person changing the Space through the API.
func (s *stack) call(method, path string, body any, headers map[string]string) (int, map[string]any) {
	var payload io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		payload = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, s.api+"/v1/spaces/"+s.space+path, payload)
	req.Header.Set("Authorization", "Bearer "+s.reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer res.Body.Close()
	var object map[string]any
	_ = json.NewDecoder(res.Body).Decode(&object)
	if object == nil {
		object = map[string]any{}
	}
	object["@etag"] = res.Header.Get("ETag")
	return res.StatusCode, object
}

// run runs tofu in a folder and gives what it printed and how it ended.
func (s *stack) run(t *testing.T, dir string, extra []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(s.tofu, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+s.cli, "TF_IN_AUTOMATION=1", "TF_INPUT=0", "CHECKPOINT_DISABLE=1",
		// A person's bearer by default: the Free plan lets an API key ask 60 times a minute, which the
		// provider waits out (as it should) and a test run should not. One test runs with a real key.
		"BOODSKAP_API_KEY="+s.reader,
	)
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("tofu did not run: %v", err)
		}
		code = exit.ExitCode()
	}
	return string(out), code
}

// ok runs tofu and fails the test when it fails.
func (s *stack) ok(t *testing.T, dir string, extra []string, args ...string) string {
	t.Helper()
	out, code := s.run(t, dir, extra, args...)
	if code != 0 {
		t.Fatalf("tofu %s ended with %d:\n%s", strings.Join(args, " "), code, out)
	}
	return out
}

// noChange is `plan -detailed-exitcode`: 0 means nothing to do.
func (s *stack) noChange(t *testing.T, dir string, extra []string) {
	t.Helper()
	out, code := s.run(t, dir, extra, "plan", "-no-color", "-input=false", "-detailed-exitcode")
	if code != 0 {
		t.Fatalf("plan after apply is not empty (exit %d):\n%s", code, out)
	}
}

func write(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func random() string {
	raw := make([]byte, 5)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func (s *stack) head() string {
	return fmt.Sprintf(`terraform {
  required_providers {
    boodskap = { source = "boodskap/boodskap" }
  }
}

provider "boodskap" {
  api_url = %q
  space   = %q
  # api_key comes from BOODSKAP_API_KEY
}
`, s.api, s.space)
}

// whole is a Space kept as code: every resource and the data source.
func whole(boardName, layout string) string {
	return fmt.Sprintf(`
resource "boodskap_space_settings" "this" {
  time_zone = "Asia/Kolkata"
  lat       = 13.08
  lon       = 80.27
}

resource "boodskap_thing_kind" "pump" {
  name    = "TF pumps"
  signals = jsonencode([{ name = "temp", type = "number", unit = "C", label = null }])
}

resource "boodskap_thing" "pump" {
  name     = "tf-pump-1"
  label    = "Pump one"
  kind     = boodskap_thing_kind.pump.id
  tags     = ["yard", "north"]
  lat      = 1.5
  lon      = 2
  settings = jsonencode({ floor = 2, shed = "b" })
}

resource "boodskap_thing" "sensor" {
  name   = "tf-sensor-1"
  parent = boodskap_thing.pump.name
}

resource "boodskap_thing_group" "yard" {
  name = "TF yard"
  kind = boodskap_thing_kind.pump.id
  tags = ["yard"]
}

resource "boodskap_board" "main" {
  name   = %q
  layout = %s
}

resource "boodskap_rule" "hot" {
  name = "TF too hot"
  definition = jsonencode({
    when = [{ kind = "signal", thing = boodskap_thing.pump.name, signal = "temp", op = "over", value = 30 }]
    then = [{ do = "alert" }]
  })
}

resource "boodskap_rule" "back" {
  definition = jsonencode({
    when = [{ kind = "back", thing = boodskap_thing.pump.name }]
    then = [{ do = "email" }]
  })
}

resource "boodskap_zone" "yard" {
  name  = "TF yard"
  shape = jsonencode({ type = "circle", center = { lat = 1, lon = 2 }, radiusM = 100 })
}

resource "boodskap_calculated_signal" "fahrenheit" {
  kind    = boodskap_thing_kind.pump.id
  name    = "tempF"
  unit    = "F"
  formula = "round([temp] * 1.8 + 32, 1)"
}

resource "boodskap_page" "home" {
  name      = "TF home"
  path      = "tf-home"
  content   = jsonencode({ sections = [{ id = "h", kind = "hero", title = "Hello" }] })
  published = true
}

resource "boodskap_api_key" "reader" {
  name   = "tf reader"
  scopes = ["things:read", "boards:read"]
}

resource "boodskap_member" "viewer" {
  user_id = "tf-someone"
  role    = "viewer"
}

data "boodskap_signals" "pump" {
  thing = boodskap_thing.pump.name
}

output "signals" {
  value = data.boodskap_signals.pump.names
}

output "rule_name" {
  value = boodskap_rule.back.name
}
`, boardName, layout)
}

const layoutOne = `jsonencode({
    blocks = [
      { id = "a", kind = "number", thing = boodskap_thing.pump.name, signal = "temp" },
      { id = "b", kind = "note", text = "hi" },
    ]
  })`

// The same layout written another way: other order of names, other white space, a number as 1.0-style text.
const layoutOneOtherwise = `"{ \"blocks\" : [ {\"signal\":\"temp\", \"kind\":\"number\",\n \"thing\":\"tf-pump-1\", \"id\":\"a\"}, {\"text\":\"hi\",\"kind\":\"note\",\"id\":\"b\"} ] }"`

func find(items any, field, value string) map[string]any {
	list, _ := items.([]any)
	for _, item := range list {
		if object, ok := item.(map[string]any); ok && object[field] == value {
			return object
		}
	}
	return nil
}

func TestASpaceAsCode(t *testing.T) {
	s := need(t)
	dir := t.TempDir()
	write(t, dir, s.head()+whole("TF yard", layoutOne))

	var boardID string
	board := func() map[string]any {
		_, list := s.call("GET", "/boards?limit=100", nil, nil)
		found := find(list["data"], "id", boardID)
		if found == nil {
			t.Fatalf("the Board is not in the Space")
		}
		return found
	}

	t.Run("apply then plan shows no change", func(t *testing.T) {
		out := s.ok(t, dir, nil, "apply", "-no-color", "-input=false", "-auto-approve")
		if !strings.Contains(out, "13 added") {
			t.Fatalf("apply did not make the 13 resources:\n%s", out)
		}
		s.noChange(t, dir, nil)

		// What it made is in the Space, through the API.
		_, list := s.call("GET", "/boards?limit=100", nil, nil)
		made := find(list["data"], "name", "TF yard")
		if made == nil {
			t.Fatalf("no Board: %v", list)
		}
		boardID, _ = made["id"].(string)
		_, rules := s.call("GET", "/rules?limit=100", nil, nil)
		if find(rules["data"], "name", "TF too hot") == nil {
			t.Fatalf("no Rule: %v", rules)
		}
		if status, thing := s.call("GET", "/things/tf-pump-1", nil, nil); status != 200 || thing["label"] != "Pump one" || thing["lat"] != 1.5 {
			t.Fatalf("the Thing: %d %v", status, thing)
		}
		if _, thing := s.call("GET", "/things/tf-sensor-1", nil, nil); thing["parent"] != "tf-pump-1" {
			t.Fatalf("the Thing inside: %v", thing)
		}
		if _, space := s.call("GET", "", nil, nil); space["timeZone"] != "Asia/Kolkata" {
			t.Fatalf("the Space's settings: %v", space)
		}
		_, pages := s.call("GET", "/pages?limit=100", nil, nil)
		if page := find(pages["data"], "path", "tf-home"); page == nil || page["published"] != true {
			t.Fatalf("the Page is not published: %v", pages)
		}
		// The Rule with no name got the API's, and it is known.
		if shown := s.ok(t, dir, nil, "output", "-no-color", "rule_name"); !strings.Contains(shown, "tf-pump-1") {
			t.Fatalf("the Rule's name: %s", shown)
		}
	})

	t.Run("the same JSON written another way is no change", func(t *testing.T) {
		write(t, dir, s.head()+whole("TF yard", layoutOneOtherwise))
		s.noChange(t, dir, nil)
		write(t, dir, s.head()+whole("TF yard", layoutOne))
		s.noChange(t, dir, nil)
	})

	t.Run("a Board changed through the API shows as a change", func(t *testing.T) {
		now := board()
		status, changed := s.call("PATCH", "/boards/"+boardID, map[string]any{"layout": map[string]any{"blocks": []any{
			map[string]any{"id": "a", "kind": "number", "thing": "tf-pump-1", "signal": "temp", "title": "Changed in the app"},
			map[string]any{"id": "b", "kind": "note", "text": "hi"},
		}}}, nil)
		if status != 200 {
			t.Fatalf("the app could not change the Board: %d %v (was %v)", status, changed, now)
		}
		out, code := s.run(t, dir, nil, "plan", "-no-color", "-input=false", "-detailed-exitcode")
		if code != 2 {
			t.Fatalf("plan saw no change (exit %d):\n%s", code, out)
		}
		if !strings.Contains(out, "boodskap_board.main will be updated in-place") || !strings.Contains(out, "0 to add, 1 to change, 0 to destroy") {
			t.Fatalf("the plan is not the Board alone:\n%s", out)
		}
		if !strings.Contains(out, "Changed in the app") {
			t.Fatalf("the plan does not show what changed:\n%s", out)
		}

		// Apply puts the Board back as the configuration says, and then nothing is left to do.
		s.ok(t, dir, nil, "apply", "-no-color", "-input=false", "-auto-approve")
		s.noChange(t, dir, nil)
		layout, _ := json.Marshal(board()["layout"])
		if strings.Contains(string(layout), "Changed in the app") {
			t.Fatalf("the Board was not put back: %s", layout)
		}
	})

	t.Run("an update sends If-Match and never overwrites a change it has not seen", func(t *testing.T) {
		// The app renames the Board; the state still holds the version from before.
		if status, _ := s.call("PATCH", "/boards/"+boardID, map[string]any{"name": "Renamed in the app"}, nil); status != 200 {
			t.Fatalf("the app could not rename the Board: %d", status)
		}
		write(t, dir, s.head()+whole("TF yard two", layoutOne))
		out, code := s.run(t, dir, nil, "apply", "-no-color", "-input=false", "-auto-approve", "-refresh=false")
		if code == 0 || !strings.Contains(out, "changed somewhere else") {
			t.Fatalf("a stale update was not refused (exit %d):\n%s", code, out)
		}
		if name := board()["name"]; name != "Renamed in the app" {
			t.Fatalf("the app's change was overwritten: %v", name)
		}
		// With a fresh read the same apply goes through.
		s.ok(t, dir, nil, "apply", "-no-color", "-input=false", "-auto-approve")
		if name := board()["name"]; name != "TF yard two" {
			t.Fatalf("the Board's name: %v", name)
		}
		s.noChange(t, dir, nil)
	})

	t.Run("something deleted in the app is planned anew", func(t *testing.T) {
		_, zones := s.call("GET", "/zones", nil, nil)
		zone := find(zones["data"], "name", "TF yard")
		if zone == nil {
			t.Fatalf("no zone: %v", zones)
		}
		if status, _ := s.call("DELETE", "/zones/"+zone["id"].(string), nil, nil); status != 200 {
			t.Fatalf("the app could not delete the zone: %d", status)
		}
		out, code := s.run(t, dir, nil, "plan", "-no-color", "-input=false", "-detailed-exitcode")
		if code != 2 || !strings.Contains(out, "boodskap_zone.yard will be created") || !strings.Contains(out, "1 to add, 0 to change, 0 to destroy") {
			t.Fatalf("a 404 did not take it out of the state (exit %d):\n%s", code, out)
		}
		s.ok(t, dir, nil, "apply", "-no-color", "-input=false", "-auto-approve")
		s.noChange(t, dir, nil)
	})

	t.Run("destroy removes what it made and leaves the Space", func(t *testing.T) {
		_, rules := s.call("GET", "/rules?limit=100", nil, nil)
		rule := find(rules["data"], "name", "TF too hot")
		_, pages := s.call("GET", "/pages?limit=100", nil, nil)
		page := find(pages["data"], "path", "tf-home")
		if rule == nil || page == nil {
			t.Fatalf("before destroy: rule %v, page %v", rule, page)
		}

		out := s.ok(t, dir, nil, "destroy", "-no-color", "-input=false", "-auto-approve")
		if !strings.Contains(out, "13 destroyed") {
			t.Fatalf("destroy:\n%s", out)
		}
		for _, path := range []string{"/things/tf-pump-1", "/things/tf-sensor-1", "/boards/" + boardID, "/rules/" + rule["id"].(string), "/pages/" + page["id"].(string), "/members/tf-someone"} {
			if status, body := s.call("GET", path, nil, nil); status != 404 {
				t.Errorf("%s is still there: %d %v", path, status, body)
			}
		}
		for path, name := range map[string]string{"/keys?limit=100": "tf reader", "/kinds": "TF pumps", "/groups": "TF yard", "/zones": "TF yard", "/calculated": "tempF"} {
			if _, list := s.call("GET", path, nil, nil); find(list["data"], "name", name) != nil {
				t.Errorf("%s still has %q", path, name)
			}
		}
		// The Space is not the provider's to delete: it is there, with its settings as they were left.
		if status, space := s.call("GET", "", nil, nil); status != 200 || space["timeZone"] != "Asia/Kolkata" {
			t.Fatalf("the Space after destroy: %d %v", status, space)
		}
		state, _ := os.ReadFile(filepath.Join(dir, "terraform.tfstate"))
		if strings.Contains(string(state), `"type": "boodskap_`) {
			t.Fatalf("the state still holds something")
		}
	})
}

func TestASecretIsNeverReadBackOrShown(t *testing.T) {
	s := need(t)
	dir := t.TempDir()
	name := "tf-hook-" + random()
	first := "first-" + random() + "-" + random() + "-aaa1"
	second := "second-" + random() + "-" + random() + "-bbb2"
	write(t, dir, s.head()+fmt.Sprintf(`
variable "hook" {
  type      = string
  sensitive = true
}

resource "boodskap_secret" "hook" {
  name  = %q
  kind  = "other"
  value = var.hook
}
`, name))

	// This test runs as the provider does for a person's Space: with an API key.
	withKey := "BOODSKAP_API_KEY=" + s.key

	shown := func(out string, what string) {
		t.Helper()
		for _, value := range []string{first, second} {
			if strings.Contains(out, value) {
				t.Fatalf("%s shows the secret's value:\n%s", what, out)
			}
		}
	}

	plan, code := s.run(t, dir, []string{withKey, "TF_VAR_hook=" + first}, "plan", "-no-color", "-input=false", "-detailed-exitcode")
	if code != 2 || !strings.Contains(plan, "(sensitive value)") {
		t.Fatalf("the first plan (exit %d):\n%s", code, plan)
	}
	shown(plan, "the plan")
	shown(s.ok(t, dir, []string{withKey, "TF_VAR_hook=" + first}, "apply", "-no-color", "-input=false", "-auto-approve"), "apply")
	s.noChange(t, dir, []string{withKey, "TF_VAR_hook=" + first})
	shown(s.ok(t, dir, []string{withKey, "TF_VAR_hook=" + first}, "show", "-no-color"), "show")

	_, list := s.call("GET", "/secrets", nil, nil)
	made := find(list["data"], "name", name)
	if made == nil || !strings.HasSuffix(made["hint"].(string), "aaa1") {
		t.Fatalf("the secret is not kept: %v", made)
	}
	// The API itself never says the value: there is nothing a read could bring back.
	if raw, _ := json.Marshal(made); strings.Contains(string(raw), first) {
		t.Fatalf("the API gave the value: %s", raw)
	}

	// Replaced somewhere else: the provider cannot see the value, and does not pretend to. No change.
	if status, _ := s.call("PATCH", "/secrets/"+made["id"].(string), map[string]any{"value": "typed-in-the-app-zzz9"}, nil); status != 200 {
		t.Fatalf("the app could not replace the value: %d", status)
	}
	s.noChange(t, dir, []string{withKey, "TF_VAR_hook=" + first})

	// A new value in the configuration replaces the old one in place: the same secret, by the same name.
	plan, code = s.run(t, dir, []string{withKey, "TF_VAR_hook=" + second}, "plan", "-no-color", "-input=false", "-detailed-exitcode")
	if code != 2 || !strings.Contains(plan, "0 to add, 1 to change, 0 to destroy") {
		t.Fatalf("the plan for a new value (exit %d):\n%s", code, plan)
	}
	shown(plan, "the plan for a new value")
	shown(s.ok(t, dir, []string{withKey, "TF_VAR_hook=" + second}, "apply", "-no-color", "-input=false", "-auto-approve"), "the second apply")
	s.noChange(t, dir, []string{withKey, "TF_VAR_hook=" + second})
	_, list = s.call("GET", "/secrets", nil, nil)
	now := find(list["data"], "name", name)
	if now == nil || now["id"] != made["id"] || !strings.HasSuffix(now["hint"].(string), "bbb2") {
		t.Fatalf("the value was not replaced in place: %v", now)
	}

	s.ok(t, dir, []string{withKey, "TF_VAR_hook=" + second}, "destroy", "-no-color", "-input=false", "-auto-approve")
	if status, _ := s.call("GET", "/secrets/"+made["id"].(string), nil, nil); status != 404 {
		t.Fatalf("the secret is still there: %d", status)
	}
}

func TestImportByNameAndById(t *testing.T) {
	s := need(t)
	dir := t.TempDir()
	boardName := "Imported " + random()
	thingName := "tf-imported-" + random()
	// The Space's settings as the configuration below says them, whichever test ran before.
	if status, _ := s.call("PATCH", "", map[string]any{"timeZone": "Asia/Kolkata", "place": map[string]any{"lat": 13.08, "lon": 80.27}}, nil); status != 200 {
		t.Fatalf("the Space's settings: %d", status)
	}
	status, made := s.call("POST", "/boards", map[string]any{"name": boardName, "layout": map[string]any{"blocks": []any{map[string]any{"id": "n", "kind": "note", "text": "made in the app"}}}}, nil)
	if status != 201 {
		t.Fatalf("no Board: %d %v", status, made)
	}
	if status, _ := s.call("POST", "/things", map[string]any{"name": thingName, "label": "Made in the app"}, nil); status != 201 {
		t.Fatalf("no Thing: %d", status)
	}
	write(t, dir, s.head()+fmt.Sprintf(`
resource "boodskap_board" "by_name" {
  name   = %q
  layout = jsonencode({ blocks = [{ kind = "note", id = "n", text = "made in the app" }] })
}

resource "boodskap_thing" "by_name" {
  name  = %q
  label = "Made in the app"
}

resource "boodskap_space_settings" "this" {
  time_zone = "Asia/Kolkata"
  lat       = 13.08
  lon       = 80.27
}
`, boardName, thingName))

	s.ok(t, dir, nil, "import", "-no-color", "-input=false", "boodskap_board.by_name", boardName)
	s.ok(t, dir, nil, "import", "-no-color", "-input=false", "boodskap_thing.by_name", thingName)
	s.ok(t, dir, nil, "import", "-no-color", "-input=false", "boodskap_space_settings.this", s.space)
	s.noChange(t, dir, nil)

	// By id too.
	other := t.TempDir()
	write(t, other, s.head()+fmt.Sprintf(`
resource "boodskap_board" "by_id" {
  name = %q
}
`, boardName))
	s.ok(t, other, nil, "import", "-no-color", "-input=false", "boodskap_board.by_id", made["id"].(string))
	s.noChange(t, other, nil)

	// A name nothing has is said plainly.
	out, code := s.run(t, other, nil, "import", "-no-color", "-input=false", "boodskap_board.by_id", "No such Board "+random())
	if code == 0 || !strings.Contains(out, "Not found by that name") {
		t.Fatalf("importing a name nothing has (exit %d):\n%s", code, out)
	}

	s.ok(t, dir, nil, "destroy", "-no-color", "-input=false", "-auto-approve")
	if status, _ := s.call("GET", "/things/"+thingName, nil, nil); status != 404 {
		t.Fatalf("the imported Thing is still there: %d", status)
	}
}

func TestTheAPIsWordsReachThePerson(t *testing.T) {
	s := need(t)
	dir := t.TempDir()
	write(t, dir, s.head()+`
resource "boodskap_calculated_signal" "wrong" {
  thing   = "tf-nothing"
  name    = "wrong"
  formula = "temp * 2"
}
`)
	out, code := s.run(t, dir, nil, "apply", "-no-color", "-input=false", "-auto-approve")
	if code == 0 || !strings.Contains(out, "Request id:") {
		t.Fatalf("a refusal is not said (exit %d):\n%s", code, out)
	}

	write(t, dir, s.head()+`
resource "boodskap_board" "wrong" {
  name   = "Wrong"
  layout = "{ not json"
}
`)
	out, code = s.run(t, dir, nil, "validate", "-no-color")
	if code == 0 || !strings.Contains(out, "Not JSON") {
		t.Fatalf("a layout that is not JSON is not refused when checked (exit %d):\n%s", code, out)
	}
}

func TestTheExampleIsValid(t *testing.T) {
	s := need(t)
	example, err := os.ReadFile(filepath.Join("..", "..", "examples", "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, dir, string(example))
	if out, code := s.run(t, dir, nil, "validate", "-no-color"); code != 0 {
		t.Fatalf("examples/main.tf is not valid:\n%s", out)
	}
}
