// SPDX-License-Identifier: Apache-2.0

// Package client is the provider's small HTTP client for the Boodskap API.
//
// It speaks to one Space with one API key. Errors come back as problem details
// (RFC 9457) and are returned as *Problem. A "slow down" (429 that is not a plan
// limit) is waited out; a plan limit is returned at once and names its meter.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// slowDown is the one meter of a 429 that means "try again soon" and not "a limit of your plan".
const slowDown = "apiRequestsPerMinute"

// Problem is an error the API answered with.
type Problem struct {
	Status    int     `json:"status"`
	Type      string  `json:"type"`
	Title     string  `json:"title"`
	Detail    string  `json:"detail"`
	Meter     string  `json:"meter"`
	Used      float64 `json:"used"`
	Limit     float64 `json:"limit"`
	RequestID string  `json:"requestId"`
}

func (p *Problem) Error() string {
	text := p.Title
	if text == "" {
		text = fmt.Sprintf("The API answered %d", p.Status)
	}
	if p.Detail != "" {
		text += ": " + p.Detail
	}
	if p.PlanLimit() {
		text += fmt.Sprintf(" (the plan limit %s is reached)", p.Meter)
	}
	return text
}

// PlanLimit says whether this is a limit of the plan: trying again does not help.
func (p *Problem) PlanLimit() bool {
	return p.Status == http.StatusTooManyRequests && p.Meter != "" && p.Meter != slowDown
}

// IsNotFound says whether err is the API's 404.
func IsNotFound(err error) bool {
	var p *Problem
	return errors.As(err, &p) && p.Status == http.StatusNotFound
}

// IsStale says whether err is the API's 412: the resource changed since it was read.
func IsStale(err error) bool {
	var p *Problem
	return errors.As(err, &p) && p.Status == http.StatusPreconditionFailed
}

// Client calls the API for one Space.
type Client struct {
	apiURL string
	space  string
	apiKey string
	http   *http.Client

	// UserAgent is sent with every request.
	UserAgent string
	// MaxWait is the longest one "slow down" is waited for.
	MaxWait time.Duration
	// Tries is how often one request is sent at most.
	Tries int
	// sleep waits, or stops early with the context. Replaced in tests.
	sleep func(context.Context, time.Duration) error
}

// New makes a client. apiURL is the API's address, space the Space's key, apiKey a key of that Space.
func New(apiURL, space, apiKey string) *Client {
	return &Client{
		apiURL:    strings.TrimRight(apiURL, "/"),
		space:     space,
		apiKey:    apiKey,
		http:      &http.Client{Timeout: 60 * time.Second},
		UserAgent: "terraform-provider-boodskap",
		MaxWait:   60 * time.Second,
		Tries:     6,
		sleep: func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		},
	}
}

// Space is the key of the Space this client is for.
func (c *Client) Space() string { return c.space }

// Request is one call. Path is what follows the Space's address ("/things/pump-1"; "" is the Space itself).
type Request struct {
	Method  string
	Path    string
	Query   url.Values
	Body    any
	IfMatch string
}

// Answer is what a call gave: the JSON object and the ETag, when there was one.
type Answer struct {
	Object map[string]any
	ETag   string
}

func randomKey() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	return hex.EncodeToString(raw)
}

// Do sends a request, waiting out a "slow down" and trying again after a failed connection.
func (c *Client) Do(ctx context.Context, r Request) (*Answer, error) {
	address := c.apiURL + "/v1/spaces/" + url.PathEscape(c.space) + r.Path
	if len(r.Query) > 0 {
		address += "?" + r.Query.Encode()
	}
	var payload []byte
	if r.Body != nil {
		var err error
		if payload, err = json.Marshal(r.Body); err != nil {
			return nil, err
		}
	}
	// A message key is random and the same for every try, so a repeat is done once.
	idempotency := ""
	if r.Method == http.MethodPost {
		idempotency = randomKey()
	}
	// Only a request that is safe to repeat is sent again after a failed connection.
	repeatable := r.Method == http.MethodGet || idempotency != ""

	var last error
	for try := 1; ; try++ {
		req, err := http.NewRequestWithContext(ctx, r.Method, address, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.UserAgent)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if idempotency != "" {
			req.Header.Set("Idempotency-Key", idempotency)
		}
		if r.IfMatch != "" {
			req.Header.Set("If-Match", r.IfMatch)
		}

		res, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Never the transport's own words: they hold the address.
			last = errors.New("the API could not be reached")
			if !repeatable || try >= c.Tries {
				return nil, last
			}
			if err := c.sleep(ctx, backOff(try)); err != nil {
				return nil, err
			}
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(res.Body, 32<<20))
		res.Body.Close()
		if readErr != nil {
			last = errors.New("the API's answer could not be read")
			if !repeatable || try >= c.Tries {
				return nil, last
			}
			if err := c.sleep(ctx, backOff(try)); err != nil {
				return nil, err
			}
			continue
		}

		if res.StatusCode >= 200 && res.StatusCode < 300 {
			answer := &Answer{ETag: res.Header.Get("ETag")}
			if len(bytes.TrimSpace(body)) > 0 {
				if err := json.Unmarshal(body, &answer.Object); err != nil {
					return nil, fmt.Errorf("the API answered %d with something that is not a JSON object", res.StatusCode)
				}
			}
			return answer, nil
		}

		problem := readProblem(res.StatusCode, body)
		retry := false
		wait := backOff(try)
		switch {
		case res.StatusCode == http.StatusTooManyRequests && !problem.PlanLimit():
			retry = true
			if after := retryAfter(res.Header.Get("Retry-After")); after > 0 {
				wait = after
			}
		case res.StatusCode == http.StatusBadGateway || res.StatusCode == http.StatusServiceUnavailable || res.StatusCode == http.StatusGatewayTimeout:
			retry = repeatable
			if after := retryAfter(res.Header.Get("Retry-After")); after > 0 {
				wait = after
			}
		}
		if !retry || try >= c.Tries {
			return nil, problem
		}
		if wait > c.MaxWait {
			wait = c.MaxWait
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// List reads every item of a list, following its cursor.
func (c *Client) List(ctx context.Context, path string, query url.Values) ([]map[string]any, error) {
	var all []map[string]any
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	for page := 0; page < 1000; page++ {
		answer, err := c.Do(ctx, Request{Method: http.MethodGet, Path: path, Query: q})
		if err != nil {
			return nil, err
		}
		items, _ := answer.Object["data"].([]any)
		for _, item := range items {
			if object, ok := item.(map[string]any); ok {
				all = append(all, object)
			}
		}
		next, _ := answer.Object["nextCursor"].(string)
		if next == "" {
			break
		}
		q.Set("cursor", next)
	}
	return all, nil
}

func readProblem(status int, body []byte) *Problem {
	problem := &Problem{}
	if err := json.Unmarshal(body, problem); err != nil || problem.Title == "" {
		problem = &Problem{Title: fmt.Sprintf("The API answered %d", status)}
	}
	problem.Status = status
	return problem
}

// retryAfter reads Retry-After as seconds or as a date. 0: it says nothing.
func retryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseFloat(value, 64); err == nil {
		if seconds < 0 {
			return 0
		}
		return time.Duration(seconds * float64(time.Second))
	}
	if at, err := http.ParseTime(value); err == nil {
		if d := time.Until(at); d > 0 {
			return d
		}
	}
	return 0
}

// backOff grows with each try: half a second, one, two, four, at most eight.
func backOff(try int) time.Duration {
	d := 500 * time.Millisecond << (try - 1)
	if d > 8*time.Second || d <= 0 {
		d = 8 * time.Second
	}
	return d
}
