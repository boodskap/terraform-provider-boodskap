// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// quick makes a client whose waits are written down and not waited.
func quick(t *testing.T, handler http.HandlerFunc) (*Client, *[]time.Duration) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c := New(server.URL+"/", "abcdefghij", "bsk_test")
	waits := &[]time.Duration{}
	c.sleep = func(_ context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		return nil
	}
	return c, waits
}

func problem(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func TestSendsBearerPathAndIfMatch(t *testing.T) {
	c, _ := quick(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bsk_test" {
			t.Errorf("authorization: %q", r.Header.Get("Authorization"))
		}
		if r.URL.Path != "/v1/spaces/abcdefghij/boards/1" {
			t.Errorf("path: %q", r.URL.Path)
		}
		if r.Header.Get("If-Match") != `"3"` {
			t.Errorf("if-match: %q", r.Header.Get("If-Match"))
		}
		if r.Header.Get("Idempotency-Key") != "" {
			t.Errorf("a PATCH carries no message key")
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["name"] != "B" {
			t.Errorf("body: %v", body)
		}
		w.Header().Set("ETag", `"4"`)
		_, _ = io.WriteString(w, `{"id":"1","name":"B"}`)
	})
	answer, err := c.Do(context.Background(), Request{Method: "PATCH", Path: "/boards/1", Body: map[string]any{"name": "B"}, IfMatch: `"3"`})
	if err != nil {
		t.Fatal(err)
	}
	if answer.ETag != `"4"` || answer.Object["name"] != "B" {
		t.Fatalf("answer: %+v", answer)
	}
}

func TestProblemBecomesAnError(t *testing.T) {
	c, waits := quick(t, func(w http.ResponseWriter, _ *http.Request) {
		problem(w, 422, `{"type":"about:blank","title":"That formula does not work","status":422,"detail":"\"temp\" is not something a formula knows.","requestId":"r-1"}`)
	})
	_, err := c.Do(context.Background(), Request{Method: "POST", Path: "/calculated", Body: map[string]any{}})
	var p *Problem
	if !errors.As(err, &p) {
		t.Fatalf("not a problem: %v", err)
	}
	if p.Status != 422 || p.Title != "That formula does not work" || p.RequestID != "r-1" || !strings.Contains(p.Error(), "not something a formula knows") {
		t.Fatalf("problem: %+v", p)
	}
	if len(*waits) != 0 {
		t.Fatalf("a 422 is never sent again, waited %v", *waits)
	}
}

func TestNotFoundAndStale(t *testing.T) {
	c, _ := quick(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			problem(w, 404, `{"type":"about:blank","title":"Thing not found","status":404}`)
			return
		}
		problem(w, 412, `{"type":"about:blank","title":"The resource changed","status":412}`)
	})
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/things/nope"})
	if !IsNotFound(err) || IsStale(err) {
		t.Fatalf("404: %v", err)
	}
	_, err = c.Do(context.Background(), Request{Method: "PATCH", Path: "/things/x", Body: map[string]any{}, IfMatch: `"1"`})
	if !IsStale(err) || IsNotFound(err) {
		t.Fatalf("412: %v", err)
	}
}

func TestSlowDownIsWaitedOut(t *testing.T) {
	var calls atomic.Int32
	c, waits := quick(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) <= 2 {
			w.Header().Set("Retry-After", "7")
			problem(w, 429, `{"type":"about:blank","title":"Slow down","status":429,"meter":"apiRequestsPerMinute"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	answer, err := c.Do(context.Background(), Request{Method: "GET", Path: "/things"})
	if err != nil || answer.Object["ok"] != true {
		t.Fatalf("answer %v, error %v", answer, err)
	}
	if calls.Load() != 3 || len(*waits) != 2 || (*waits)[0] != 7*time.Second {
		t.Fatalf("calls %d, waits %v", calls.Load(), *waits)
	}
}

func TestSlowDownIsNotWaitedForLongerThanMaxWait(t *testing.T) {
	var calls atomic.Int32
	c, waits := quick(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "3600")
		problem(w, 429, `{"type":"about:blank","title":"Slow down","status":429}`)
	})
	c.Tries = 3
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: "/things"})
	var p *Problem
	if !errors.As(err, &p) || p.Status != 429 {
		t.Fatalf("error: %v", err)
	}
	if calls.Load() != 3 || len(*waits) != 2 || (*waits)[0] != c.MaxWait {
		t.Fatalf("calls %d, waits %v", calls.Load(), *waits)
	}
}

func TestPlanLimitStopsAtOnceAndNamesTheMeter(t *testing.T) {
	var calls atomic.Int32
	c, waits := quick(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "5")
		problem(w, 429, `{"type":"about:blank","title":"Limit reached","status":429,"meter":"things","used":10,"limit":10}`)
	})
	_, err := c.Do(context.Background(), Request{Method: "POST", Path: "/things", Body: map[string]any{"name": "a"}})
	var p *Problem
	if !errors.As(err, &p) || !p.PlanLimit() || p.Meter != "things" || !strings.Contains(p.Error(), "things") {
		t.Fatalf("error: %v", err)
	}
	if calls.Load() != 1 || len(*waits) != 0 {
		t.Fatalf("a plan limit is not tried again: calls %d, waits %v", calls.Load(), *waits)
	}
}

func TestACreateIsRepeatedWithTheSameRandomKey(t *testing.T) {
	var keys []string
	var calls atomic.Int32
	c, _ := quick(t, func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		if calls.Add(1) == 1 {
			problem(w, 503, `{"type":"about:blank","title":"Not now","status":503}`)
			return
		}
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"id":"1"}`)
	})
	if _, err := c.Do(context.Background(), Request{Method: "POST", Path: "/boards", Body: map[string]any{"name": "B"}}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] || len(keys[0]) != 32 {
		t.Fatalf("keys: %v", keys)
	}
	// Another create has another key: never a counter.
	if _, err := c.Do(context.Background(), Request{Method: "POST", Path: "/boards", Body: map[string]any{"name": "C"}}); err != nil {
		t.Fatal(err)
	}
	if keys[2] == keys[0] {
		t.Fatalf("two creates share a key: %v", keys)
	}
}

func TestAChangeIsNotRepeatedAfterAServerError(t *testing.T) {
	var calls atomic.Int32
	c, _ := quick(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		problem(w, 503, `{"type":"about:blank","title":"Not now","status":503}`)
	})
	if _, err := c.Do(context.Background(), Request{Method: "PATCH", Path: "/boards/1", Body: map[string]any{}}); err == nil {
		t.Fatal("no error")
	}
	if calls.Load() != 1 {
		t.Fatalf("a PATCH was sent %d times", calls.Load())
	}
}

func TestAnErrorThatIsNoProblemStillSaysTheStatus(t *testing.T) {
	c, _ := quick(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(500)
		_, _ = io.WriteString(w, "<html>oops</html>")
	})
	_, err := c.Do(context.Background(), Request{Method: "DELETE", Path: "/boards/1"})
	var p *Problem
	if !errors.As(err, &p) || p.Status != 500 || !strings.Contains(p.Error(), "500") || strings.Contains(p.Error(), "oops") {
		t.Fatalf("error: %v", err)
	}
}

func TestAConnectionErrorDoesNotSayTheAddress(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	address := server.URL
	server.Close()
	c := New(address, "abcdefghij", "bsk_test")
	c.Tries = 2
	c.sleep = func(context.Context, time.Duration) error { return nil }
	_, err := c.Do(context.Background(), Request{Method: "GET", Path: ""})
	if err == nil || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "bsk_test") {
		t.Fatalf("error: %v", err)
	}
}

func TestListFollowsTheCursor(t *testing.T) {
	c, _ := quick(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != "2" {
			t.Errorf("the query is kept on every page: %q", r.URL.RawQuery)
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			_, _ = io.WriteString(w, `{"data":[{"name":"a"},{"name":"b"}],"nextCursor":"n1"}`)
		case "n1":
			_, _ = io.WriteString(w, `{"data":[{"name":"c"}],"nextCursor":null}`)
		default:
			t.Errorf("cursor: %q", r.URL.Query().Get("cursor"))
		}
	})
	items, err := c.List(context.Background(), "/things", map[string][]string{"limit": {"2"}})
	if err != nil || len(items) != 3 || items[2]["name"] != "c" {
		t.Fatalf("items %v, error %v", items, err)
	}
}

func TestRetryAfterAsADate(t *testing.T) {
	at := time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)
	if d := retryAfter(at); d < 80*time.Second || d > 91*time.Second {
		t.Fatalf("date: %v", d)
	}
	if retryAfter("soon") != 0 || retryAfter("") != 0 || retryAfter("-4") != 0 {
		t.Fatal("what cannot be read is nothing")
	}
}
