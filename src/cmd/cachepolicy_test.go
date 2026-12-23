// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseCachePolicyFlags(t *testing.T) {
	tests := []struct {
		name         string
		mode, until  string
		allowDefault bool
		want         *cachePolicy
		wantErr      string
	}{
		{name: "no flags", want: nil},
		{name: "mode is case-insensitive", mode: "pre_cache", want: &cachePolicy{Mode: "PRE_CACHE"}},
		{name: "on demand", mode: "ON_DEMAND", want: &cachePolicy{Mode: "ON_DEMAND"}},
		{name: "disabled is not a write value", mode: "DISABLED", allowDefault: true, wantErr: "--cache-policy must be one of PRE_CACHE, ON_DEMAND, default, got \"DISABLED\""},
		{name: "until is sent in UTC", mode: "PRE_CACHE", until: "2026-12-31T08:00:00+08:00", want: &cachePolicy{Mode: "PRE_CACHE", EndsAt: "2026-12-31T00:00:00Z"}},
		{name: "default resets on update", mode: "default", allowDefault: true, want: nil},
		{name: "default is not a create value", mode: "default", wantErr: "--cache-policy must be one of PRE_CACHE, ON_DEMAND, got \"DEFAULT\""},
		{name: "unknown mode", mode: "EAGER", allowDefault: true, wantErr: `got "EAGER"`},
		{name: "until without mode", until: "2026-12-31T00:00:00Z", wantErr: "--pre-cache-until needs --cache-policy PRE_CACHE"},
		{name: "until with on demand", mode: "ON_DEMAND", until: "2026-12-31T00:00:00Z", wantErr: "got ON_DEMAND"},
		{name: "until with default", mode: "default", until: "2026-12-31T00:00:00Z", allowDefault: true, wantErr: "--pre-cache-until needs"},
		{name: "until not RFC 3339", mode: "PRE_CACHE", until: "2026-12-31", wantErr: "must be an RFC 3339 time"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCachePolicyFlags(tt.mode, tt.until, tt.allowDefault)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// The create body leaves cachePolicy out unless the user set one, so that GDN's
// default applies; the field is not nullable on create.
func TestCreateVersionReqCachePolicyWireBody(t *testing.T) {
	without, err := json.Marshal(createVersionReq{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(without), "cachePolicy") {
		t.Errorf("body without a policy = %s, want no cachePolicy", without)
	}
	with, err := json.Marshal(createVersionReq{CachePolicy: &cachePolicy{Mode: "PRE_CACHE", EndsAt: "2026-12-31T00:00:00Z"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(with), `"cachePolicy":{"mode":"PRE_CACHE","endsAt":"2026-12-31T00:00:00Z"}`) {
		t.Errorf("body = %s", with)
	}
}

type recordedRequest struct {
	method, path, body string
}

// cachePolicyServer answers each request with the next response and records
// what it received.
type cachePolicyServer struct {
	mu        sync.Mutex
	requests  []recordedRequest
	responses []func(w http.ResponseWriter)
}

func (s *cachePolicyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	n := len(s.requests)
	s.requests = append(s.requests, recordedRequest{r.Method, r.URL.Path, string(raw)})
	s.mu.Unlock()
	if n >= len(s.responses) {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	s.responses[n](w)
}

func (s *cachePolicyServer) recorded() []recordedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedRequest(nil), s.requests...)
}

func respondJSON(body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) { writeJSON(w, body) }
}

func respondProblem(status int, retryAfter, problemType, detail string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"type":%q,"status":%d,"detail":%q,"requestId":"req-7"}`, problemType, status, detail)
	}
}

func TestUpdateVersionSendsCachePolicy(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){
		respondJSON(`{"id":"ver-1","cachePolicy":{"mode":"PRE_CACHE","endsAt":"2026-12-31T00:00:00Z"}}`),
	}}
	srv := newTLSTestServer(s)
	defer srv.Close()

	ver, err := newPortal(srv.URL, "k", "o", secureClient).updateVersion(context.Background(), "app-1", "ver-1",
		updateVersionReq{CachePolicy: &cachePolicy{Mode: "PRE_CACHE", EndsAt: "2026-12-31T00:00:00Z"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := s.recorded()
	if len(got) != 1 || got[0].method != http.MethodPatch || got[0].path != "/v2/orgs/o/gdn/apps/app-1/versions/ver-1" {
		t.Fatalf("requests = %+v", got)
	}
	if got[0].body != `{"cachePolicy":{"mode":"PRE_CACHE","endsAt":"2026-12-31T00:00:00Z"}}` {
		t.Errorf("body = %s", got[0].body)
	}
	if ver.CachePolicy == nil || ver.CachePolicy.String() != "PRE_CACHE until 2026-12-31T00:00:00Z" {
		t.Errorf("stored policy = %+v", ver.CachePolicy)
	}
}

// "default" sends null, which removes the stored policy.
func TestUpdateVersionDefaultSendsNull(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){respondJSON(`{"id":"ver-1"}`)}}
	srv := newTLSTestServer(s)
	defer srv.Close()

	ver, err := newPortal(srv.URL, "k", "o", secureClient).updateVersion(context.Background(), "app-1", "ver-1", updateVersionReq{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.recorded(); len(got) != 1 || got[0].body != `{"cachePolicy":null}` {
		t.Errorf("requests = %+v, want one body {\"cachePolicy\":null}", got)
	}
	if p := storedCachePolicy(ver); p.Mode != "ON_DEMAND" {
		t.Errorf("stored policy = %+v, want ON_DEMAND", p)
	}
}

// A 503 concurrent-update wrote nothing, so the CLI sends the same body again
// after the Retry-After delay. The delay is longer than the first backoff
// step, so the elapsed time shows that Retry-After was used.
func TestUpdateVersionRetriesConcurrentUpdateAfterRetryAfter(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){
		respondProblem(http.StatusServiceUnavailable, "2", problemConcurrentUpdate, "the version changed while the request ran"),
		respondJSON(`{"id":"ver-1","cachePolicy":{"mode":"PRE_CACHE"}}`),
	}}
	srv := newTLSTestServer(s)
	defer srv.Close()

	var logged []string
	log := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	start := time.Now()
	ver, err := newPortal(srv.URL, "k", "o", secureClient).updateVersion(context.Background(), "app-1", "ver-1",
		updateVersionReq{CachePolicy: &cachePolicy{Mode: "PRE_CACHE"}}, log)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 2*time.Second {
		t.Errorf("elapsed = %s, want at least the 2s Retry-After", elapsed)
	}
	got := s.recorded()
	if len(got) != 2 || got[0].body != got[1].body || got[1].method != http.MethodPatch {
		t.Errorf("requests = %+v, want the same PATCH twice", got)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "retrying in 2s") {
		t.Errorf("log = %q, want one retry line with the Retry-After delay", logged)
	}
	if ver.CachePolicy == nil || ver.CachePolicy.Mode != "PRE_CACHE" {
		t.Errorf("stored policy = %+v", ver.CachePolicy)
	}
}

func TestUpdateVersionEntitlementRefusalIsExplained(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){
		respondProblem(http.StatusForbidden, "", problemInsufficientEntitlement, "pre-caching is not available"),
	}}
	srv := newTLSTestServer(s)
	defer srv.Close()

	_, err := newPortal(srv.URL, "k", "o", secureClient).updateVersion(context.Background(), "app-1", "ver-1",
		updateVersionReq{CachePolicy: &cachePolicy{Mode: "PRE_CACHE"}}, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"ver-1", "app-1", "pre-caching is not available to this account", "request ID req-7"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q:\n%v", want, err)
		}
	}
	var se *httpStatusError
	if !errors.As(err, &se) || se.Code != http.StatusForbidden {
		t.Errorf("error does not wrap the 403: %v", err)
	}
	if n := len(s.recorded()); n != 1 {
		t.Errorf("requests = %d, want 1", n)
	}
}

func TestCachePolicyWriteErrorConcurrentUpdateExhausted(t *testing.T) {
	se := &httpStatusError{Code: http.StatusServiceUnavailable, Status: "503 Service Unavailable",
		Body: `{"type":"urn:kaizen:problem-details:concurrent-update","detail":"lost to another write","requestId":"req-9"}`}
	err := cachePolicyWriteError("app-1", "ver-1", se)
	for _, want := range []string{"was not changed", "Nothing was written", "Run the command again", "request ID req-9"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q:\n%v", want, err)
		}
	}
	if !errors.Is(err, se) {
		t.Errorf("error does not wrap the 503: %v", err)
	}
}

func TestCachePolicyWriteErrorBadRequestShowsGDNDetail(t *testing.T) {
	se := &httpStatusError{Code: http.StatusBadRequest, Body: `{"type":"urn:kaizen:problem-details:bad-request","detail":"cachePolicy.endsAt: more than 366 days after the request"}`}
	err := cachePolicyWriteError("app-1", "ver-1", se)
	if !strings.Contains(err.Error(), "GDN refused the cache policy") || !strings.Contains(err.Error(), "more than 366 days") {
		t.Errorf("error = %v", err)
	}
}

const sampleCacheStatus = `{
  "cachePolicy": {"mode": "PRE_CACHE"},
  "state": "IN_PROGRESS",
  "reason": "WAITING",
  "readiness": "PARTIAL",
  "coverageAreas": [
    {"name": "us-west", "state": "CACHED", "readiness": "ALL"},
    {"name": "us-south", "state": "IN_PROGRESS", "reason": "WAITING", "readiness": "NONE"}
  ],
  "artifacts": [
    {
      "artifact": {"id": "art-1", "type": "RESOURCE", "orgName": "myorg", "name": "game", "versionId": "1.0.1", "size": 2048},
      "state": "IN_PROGRESS",
      "readiness": "PARTIAL",
      "coverageAreas": [{"name": "us-west", "state": "CACHED", "readiness": "ALL"}],
      "futureField": true
    }
  ]
}`

func TestGetVersionCacheStatus(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){respondJSON(sampleCacheStatus)}}
	srv := newTLSTestServer(s)
	defer srv.Close()

	status, raw, err := newPortal(srv.URL, "k", "o", secureClient).getVersionCacheStatus(context.Background(), "app-1", "ver-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.recorded(); len(got) != 1 || got[0].method != http.MethodGet || got[0].path != "/v2/orgs/o/gdn/apps/app-1/versions/ver-1/cache-status" {
		t.Fatalf("requests = %+v", got)
	}
	if status.State != "IN_PROGRESS" || status.Reason != "WAITING" || status.Readiness != "PARTIAL" || len(status.CoverageAreas) != 2 {
		t.Errorf("status = %+v", status)
	}
	if len(status.Artifacts) != 1 || status.Artifacts[0].Artifact.ngcURI() != "ngc://myorg/game:1.0.1" {
		t.Errorf("artifacts = %+v", status.Artifacts)
	}
	if !strings.Contains(string(raw), `"futureField": true`) {
		t.Errorf("raw response lost a field the CLI does not know:\n%s", raw)
	}
}

func TestGetVersionCacheStatusNotFoundIsExplained(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){
		respondProblem(http.StatusNotFound, "", "urn:kaizen:problem-details:not-found", "not found"),
	}}
	srv := newTLSTestServer(s)
	defer srv.Close()

	_, _, err := newPortal(srv.URL, "k", "o", secureClient).getVersionCacheStatus(context.Background(), "app-1", "ver-1")
	if err == nil || !strings.Contains(err.Error(), "does not offer cache status") || !strings.Contains(err.Error(), "gdn app version list --app-id app-1") {
		t.Errorf("error = %v", err)
	}
}

func TestPrintVersionCacheStatus(t *testing.T) {
	var status versionCacheStatus
	if err := json.Unmarshal([]byte(sampleCacheStatus), &status); err != nil {
		t.Fatal(err)
	}
	status.CachePolicy = cachePolicy{Mode: "DISABLED"}
	status.CoverageAreas = append(status.CoverageAreas, coverageAreaCacheStatus{Name: "eu-north", State: "SOME_NEW_STATE", Readiness: "NONE"})
	out := captureStdout(t, func() { printVersionCacheStatus("app-1", "ver-1", &status) })
	for _, want := range []string{
		"Cache status of version ver-1 (app app-1)",
		"policy:    DISABLED",
		"state:     IN_PROGRESS (WAITING)",
		"readiness: PARTIAL",
		"us-south",
		"SOME_NEW_STATE",
		"ngc://myorg/game:1.0.1 (art-1, ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func setCachePolicyEnv(t *testing.T, url string) {
	t.Helper()
	t.Setenv("NGC_API_KEY", "k")
	t.Setenv("NGC_ORG", "o")
	t.Setenv("NGC_BASE_URL", url)
}

func TestRunUpdateVersionJSON(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){
		respondJSON(`{"id":"ver-1","cachePolicy":{"mode":"PRE_CACHE","endsAt":"2026-12-31T00:00:00Z"}}`),
	}}
	srv := newTLSTestServer(s)
	defer srv.Close()
	setCachePolicyEnv(t, srv.URL)

	var err error
	out := captureStdout(t, func() {
		err = runUpdateVersion([]string{"--app-id", "app-1", "--version-id", "ver-1", "--cache-policy", "pre_cache", "--pre-cache-until", "2026-12-31T00:00:00Z", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		AppID       string      `json:"app_id"`
		VersionID   string      `json:"version_id"`
		CachePolicy cachePolicy `json:"cache_policy"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if got.AppID != "app-1" || got.VersionID != "ver-1" || got.CachePolicy != (cachePolicy{Mode: "PRE_CACHE", EndsAt: "2026-12-31T00:00:00Z"}) {
		t.Errorf("output = %+v", got)
	}
}

// An environment that does not offer cache policies ignores the field and
// returns the version without it; the CLI must not report the write as done.
func TestRunUpdateVersionWarnsWhenPolicyIgnored(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){respondJSON(`{"id":"ver-1"}`)}}
	srv := newTLSTestServer(s)
	defer srv.Close()
	setCachePolicyEnv(t, srv.URL)

	var err error
	stdout, stderr := captureOutput(t, func() {
		err = runUpdateVersion([]string{"--app-id", "app-1", "--version-id", "ver-1", "--cache-policy", "PRE_CACHE"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "GDN did not store the cache policy of version ver-1") {
		t.Errorf("stderr = %q, want the ignored-policy warning", stderr)
	}
	if !strings.Contains(stdout, "to ON_DEMAND") {
		t.Errorf("stdout = %q, want the policy GDN stored", stdout)
	}
}

func TestRunUpdateVersionDryRunSendsNothing(t *testing.T) {
	s := &cachePolicyServer{}
	srv := newTLSTestServer(s)
	defer srv.Close()
	setCachePolicyEnv(t, srv.URL)

	var err error
	out := captureStdout(t, func() {
		err = runUpdateVersion([]string{"--app-id", "app-1", "--version-id", "ver-1", "--cache-policy", "default", "--dry-run"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[dry-run] would set the cache policy of version ver-1 (app app-1) to GDN's default (ON_DEMAND)") {
		t.Errorf("output = %q", out)
	}
	if n := len(s.recorded()); n != 0 {
		t.Errorf("requests = %d, want none", n)
	}
}

func TestRunUpdateVersionRequiresCachePolicy(t *testing.T) {
	var err error
	_, stderr := captureOutput(t, func() {
		err = runUpdateVersion([]string{"--app-id", "app-1", "--version-id", "ver-1"})
	})
	if err == nil || !strings.Contains(stderr, "--cache-policy is required") {
		t.Errorf("err = %v, stderr = %q", err, stderr)
	}
}

func TestRunVersionCacheStatusJSONPrintsGDNResponse(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){respondJSON(sampleCacheStatus)}}
	srv := newTLSTestServer(s)
	defer srv.Close()
	setCachePolicyEnv(t, srv.URL)

	var err error
	out := captureStdout(t, func() {
		err = runVersionCacheStatus([]string{"--app-id", "app-1", "--version-id", "ver-1", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	_ = json.Unmarshal([]byte(sampleCacheStatus), &want)
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("output = %s\nwant GDN's response %s", gotJSON, wantJSON)
	}
}

func TestPrintVersionListShowsCachePolicy(t *testing.T) {
	versions := []gdnVersion{
		{ID: "ver-1", VersionName: "1.0.0"},
		{ID: "ver-2", VersionName: "1.1.0", CachePolicy: &cachePolicy{Mode: "PRE_CACHE", EndsAt: "2026-12-31T00:00:00Z"}},
		{ID: "ver-3", VersionName: "1.2.0", CachePolicy: &cachePolicy{Mode: "DISABLED"}},
	}
	var err error
	out := captureStdout(t, func() { err = printVersionList("app-1", versions, "ver-2", true) })
	if err != nil {
		t.Fatal(err)
	}
	var items []versionListItem
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if len(items) != 3 || items[0].CachePolicy.Mode != "ON_DEMAND" || items[1].CachePolicy.EndsAt != "2026-12-31T00:00:00Z" || items[2].CachePolicy.Mode != "DISABLED" {
		t.Errorf("items = %+v", items)
	}

	out = captureStdout(t, func() { err = printVersionList("app-1", versions, "ver-2", false) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "1.0.0 (ver-1) cache: ON_DEMAND") || !strings.Contains(out, "1.1.0 (ver-2) cache: PRE_CACHE until 2026-12-31T00:00:00Z") ||
		!strings.Contains(out, "1.2.0 (ver-3) cache: DISABLED") {
		t.Errorf("human output:\n%s", out)
	}
}

// app version add sends the policy in the create request and makes no other
// write to the version or app: neither the cache policy nor the default
// version needs a follow-up PATCH.
func TestPublishAddVersionSendsCachePolicyInCreateBody(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){
		respondJSON(`{"id":"ver-2","status":"READY","cachePolicy":{"mode":"PRE_CACHE"}}`),
	}}
	srv := newTLSTestServer(s)
	defer srv.Close()

	portal := newPortal(srv.URL, "k", "o", secureClient)
	ngc := newNGC(srv.URL, "k", coordinates{Org: "o", Type: "RESOURCE", Name: "my-app-1", Version: "1.1"}, secureClient)
	var logged []string
	_, err := publish(context.Background(), ngc, portal, options{
		ExistingAppID:  "app-1",
		Resources:      []resourceRef{{Name: "my-app-1", Version: "1.1"}},
		ExecutablePath: "app.exe",
		CachePolicy:    &cachePolicy{Mode: "PRE_CACHE"},
	}, func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	if err != nil {
		t.Fatal(err)
	}
	got := s.recorded()
	if len(got) != 1 {
		t.Fatalf("requests = %+v, want only the create request", got)
	}
	if got[0].method != http.MethodPost || got[0].path != "/v2/orgs/o/gdn/apps/app-1/versions" || !strings.Contains(got[0].body, `"cachePolicy":{"mode":"PRE_CACHE"}`) {
		t.Errorf("create = %+v", got[0])
	}
	for _, line := range logged {
		if strings.Contains(line, "did not store the cache policy") {
			t.Errorf("unexpected warning: %s", line)
		}
	}
}

func TestPublishCreateAppWarnsWhenCachePolicyIgnored(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){
		respondJSON(`{"id":"app-new","versions":[{"id":"ver-1"}]}`),
		respondJSON(`{"id":"app-new"}`),
	}}
	srv := newTLSTestServer(s)
	defer srv.Close()

	portal := newPortal(srv.URL, "k", "o", secureClient)
	ngc := newNGC(srv.URL, "k", coordinates{Org: "o", Type: "RESOURCE", Name: "my-app-1", Version: "1.0"}, secureClient)
	var logged []string
	_, err := publish(context.Background(), ngc, portal, options{
		AppName:        "New App",
		SeatType:       "WINDOWS",
		AllowDuplicate: true,
		Resources:      []resourceRef{{Name: "my-app-1", Version: "1.0"}},
		ExecutablePath: "app.exe",
		CachePolicy:    &cachePolicy{Mode: "ON_DEMAND"},
	}, func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	if err != nil {
		t.Fatal(err)
	}
	got := s.recorded()
	if len(got) == 0 || got[0].method != http.MethodPost || !strings.Contains(got[0].body, `"version":{`) || !strings.Contains(got[0].body, `"cachePolicy":{"mode":"ON_DEMAND"}`) {
		t.Errorf("create = %+v", got)
	}
	if !strings.Contains(strings.Join(logged, "\n"), "GDN did not store the cache policy of version ver-1") {
		t.Errorf("log = %q, want the ignored-policy warning", logged)
	}
}

// The CLI writes only PRE_CACHE and ON_DEMAND. DISABLED is refused before any
// request, and on version add before any upload.
func TestDisabledCachePolicyIsRefusedBeforeAnyRequest(t *testing.T) {
	s := &cachePolicyServer{}
	srv := newTLSTestServer(s)
	defer srv.Close()
	setCachePolicyEnv(t, srv.URL)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.exe"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	commands := map[string]func() error{
		"app version update": func() error {
			return runUpdateVersion([]string{"--app-id", "app-1", "--version-id", "ver-1", "--cache-policy", "DISABLED"})
		},
		"app version add": func() error {
			return runAddVersion([]string{"--app-id", "app-1", "--dir", dir, "--version", "1.1", "--app-name", "my-app-1", "--cache-policy", "disabled"})
		},
		"app create": func() error {
			return runCreateApp([]string{"--dir", dir, "--version", "1.0", "--app-name", "my-app-1", "--instances", "NVIDIA T5", "--cache-policy", "DISABLED"})
		},
	}
	for name, run := range commands {
		t.Run(name, func(t *testing.T) {
			var err error
			_, stderr := captureOutput(t, func() { err = run() })
			if err == nil {
				t.Fatal("expected an error")
			}
			if msg := err.Error() + stderr; !strings.Contains(msg, `got "DISABLED"`) {
				t.Errorf("error = %v, stderr = %q, want the refused DISABLED", err, stderr)
			}
			if got := s.recorded(); len(got) != 0 {
				t.Errorf("requests = %+v, want none", got)
			}
		})
	}
}
