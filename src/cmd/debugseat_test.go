// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestListDebugSeatsPath(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		writeJSON(w, `{"seats":[{"name":"seat-1","status":"READY","id":"gdn-1","appVersion":{"appId":"app-1","version":"1.0.0"}}]}`)
	}))
	defer srv.Close()

	c := newDebugSeat(srv.URL, "secret", "myorg", http.DefaultClient)
	seats, err := c.listDebugSeats(context.Background())
	if err != nil {
		t.Fatalf("listDebugSeats: %v", err)
	}
	if gotPath != "/v1/orgs/myorg/gdn-debug/debug-seats" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Bearer secret" {
		t.Errorf("auth = %q", gotAuth)
	}
	if len(seats) != 1 || seats[0].ID != "gdn-1" {
		t.Errorf("seats = %+v", seats)
	}
}

func TestGetDebugSeatPath(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		writeJSON(w, `{"id":"gdn-9","name":"seat-9","status":"READY","appVersion":{"appId":"a","version":"1.0.0"}}`)
	}))
	defer srv.Close()

	c := newDebugSeat(srv.URL, "k", "o", http.DefaultClient)
	seat, err := c.getDebugSeat(context.Background(), "gdn-9")
	if err != nil {
		t.Fatalf("getDebugSeat: %v", err)
	}
	if gotPath != "/v1/orgs/o/gdn-debug/debug-seats/gdn-9" {
		t.Errorf("path = %q", gotPath)
	}
	if seat.ID != "gdn-9" {
		t.Errorf("seat = %+v", seat)
	}
}

func TestCreateDebugSeatBody(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody createDebugSeatReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		writeJSON(w, `{"id":"gdn-1","status":"PROVISIONING","zone":"zone-a","prewarmed":true}`)
	}))
	defer srv.Close()

	c := newDebugSeat(srv.URL, "k", "o", http.DefaultClient)
	resp, err := c.createDebugSeat(context.Background(), createDebugSeatReq{
		Name:           "seat-1",
		CoverageArea:   "us-east",
		InstanceType:   "l40s",
		AppVersion:     debugSeatAppVersion{AppID: "app-1", Version: "1.0.0"},
		OsType:         "Windows",
		RequirePrewarm: true,
		PasswordKey:    `{"kty":"RSA"}`,
	})
	if err != nil {
		t.Fatalf("createDebugSeat: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/orgs/o/gdn-debug/debug-seats" {
		t.Errorf("method/path = %s %s", gotMethod, gotPath)
	}
	if gotBody.Name != "seat-1" || gotBody.CoverageArea != "us-east" || gotBody.AppVersion.AppID != "app-1" || gotBody.OsType != "Windows" || !gotBody.RequirePrewarm {
		t.Errorf("body = %+v", gotBody)
	}
	if resp.ID != "gdn-1" || !resp.Prewarmed {
		t.Errorf("resp = %+v", resp)
	}
}

func TestUpdateDebugSeatPath(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody updateDebugSeatReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		writeJSON(w, `{"id":"gdn-1","expiresAt":"2026-11-10T00:00:00Z"}`)
	}))
	defer srv.Close()

	c := newDebugSeat(srv.URL, "k", "o", http.DefaultClient)
	extend := int64(3600)
	resp, err := c.updateDebugSeat(context.Background(), "gdn-1", updateDebugSeatReq{ExtendBy: &extend})
	if err != nil {
		t.Fatalf("updateDebugSeat: %v", err)
	}
	if gotMethod != http.MethodPatch || gotPath != "/v1/orgs/o/gdn-debug/debug-seats/gdn-1" {
		t.Errorf("method/path = %s %s", gotMethod, gotPath)
	}
	if gotBody.ExtendBy == nil || *gotBody.ExtendBy != 3600 {
		t.Errorf("body = %+v", gotBody)
	}
	if resp.ID != "gdn-1" || resp.ExpiresAt == "" {
		t.Errorf("resp = %+v", resp)
	}
}

func TestDeleteDebugSeatPath(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := newDebugSeat(srv.URL, "k", "o", http.DefaultClient).deleteDebugSeat(context.Background(), "gdn-1"); err != nil {
		t.Fatalf("deleteDebugSeat: %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/v1/orgs/o/gdn-debug/debug-seats/gdn-1" {
		t.Errorf("method/path = %s %s", gotMethod, gotPath)
	}
}

func TestCoverageAreaCapacityConfigPaths(t *testing.T) {
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.RequestURI())
		switch r.URL.Path {
		case "/v1/orgs/o/gdn-debug/debug-seats/coverage-areas":
			writeJSON(w, `{"coverageAreas":[{"id":"us-east","osTypes":["Windows"],"prewarmAvailable":true}]}`)
		case "/v1/orgs/o/gdn-debug/debug-seats/capacity":
			writeJSON(w, `{"capacity":[{"zone":"zone-a","capacity":10,"available":3}],"org":{"capacity":4,"available":1}}`)
		default:
			writeJSON(w, `{"instanceTypes":[{"id":"l40s","enabled":true,"osTypes":["Windows"]}],"enabled":true,"osTypes":["Windows"]}`)
		}
	}))
	defer srv.Close()

	c := newDebugSeat(srv.URL, "k", "o", http.DefaultClient)
	areas, err := c.listCoverageAreas(context.Background(), "app 1")
	if err != nil || len(areas) != 1 || areas[0].ID != "us-east" || areas[0].PrewarmAvailable == nil || !*areas[0].PrewarmAvailable {
		t.Fatalf("listCoverageAreas: %v %+v", err, areas)
	}
	orgCap, err := c.getOrgCapacity(context.Background())
	if err != nil || orgCap == nil || orgCap.Capacity != 4 || orgCap.Available != 1 {
		t.Fatalf("getOrgCapacity: %v %+v", err, orgCap)
	}
	cfg, err := c.getCoverageAreaConfig(context.Background(), "us-east")
	if err != nil || !cfg.Enabled || len(cfg.InstanceTypes) != 1 || cfg.InstanceTypes[0].ID != "l40s" {
		t.Fatalf("getCoverageAreaConfig: %v %+v", err, cfg)
	}
	want := []string{
		"/v1/orgs/o/gdn-debug/debug-seats/coverage-areas?appId=app+1",
		"/v1/orgs/o/gdn-debug/debug-seats/capacity",
		"/v1/orgs/o/gdn-debug/debug-seats/coverage-areas/us-east/config",
	}
	for i, w := range want {
		if requests[i] != w {
			t.Errorf("request %d = %q, want %q", i, requests[i], w)
		}
	}
}

func TestSeatURLEscapesTheSeatID(t *testing.T) {
	var gotRawPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRawPath = r.URL.EscapedPath()
		writeJSON(w, `{"id":"a/b","name":"x","status":"READY","appVersion":{"appId":"a","version":"1"}}`)
	}))
	defer srv.Close()

	if _, err := newDebugSeat(srv.URL, "k", "o", http.DefaultClient).getDebugSeat(context.Background(), "a/b"); err != nil {
		t.Fatalf("getDebugSeat: %v", err)
	}
	if gotRawPath != "/v1/orgs/o/gdn-debug/debug-seats/a%2Fb" {
		t.Errorf("escaped path = %q, want the seat id as one segment", gotRawPath)
	}
}

func TestDebugSeatViewShowsSeatIDAndCoverageAreaOnly(t *testing.T) {
	var seat debugSeat
	// streamLookupId differs from id only to show seat_id comes from id.
	if err := json.Unmarshal([]byte(`{"id":"gdn-1","streamLookupId":"deprecated-1","vmId":"vm-1","name":"a","status":"READY","coverageArea":"us-east","zone":"zone-a","osType":"Linux","prewarmed":true,"appVersion":{"appId":"a","version":"1"}}`), &seat); err != nil {
		t.Fatal(err)
	}
	view, err := buildDebugSeatView(seat, false, false, "")
	if err != nil {
		t.Fatalf("buildDebugSeatView: %v", err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["seat_id"] != "gdn-1" || got["coverage_area"] != "us-east" || got["os_type"] != "Linux" || got["prewarmed"] != true {
		t.Errorf("view JSON = %s", raw)
	}
	for _, k := range []string{"vm_id", "das_vm_id", "zone"} {
		if _, ok := got[k]; ok {
			t.Errorf("view JSON has %q: %s", k, raw)
		}
	}
	if strings.Contains(string(raw), "vm-1") || strings.Contains(string(raw), "zone-a") {
		t.Errorf("view JSON leaks the vm id or zone: %s", raw)
	}
}

func TestCreateDebugSeatOmitsUnsetPlacementFields(t *testing.T) {
	raw, err := json.Marshal(createDebugSeatReq{Name: "a", CoverageArea: "us-east"})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"osType", "requirePrewarm", "zone", "poolPrefix"} {
		if strings.Contains(string(raw), `"`+field+`"`) {
			t.Errorf("request body has %s: %s", field, raw)
		}
	}
}

func TestValidateDebugSeatPlacement(t *testing.T) {
	for _, tt := range []struct {
		name, osType   string
		prewarm, ssh   bool
		sshKey         string
		wantOS, errHas string
	}{
		{name: "defaults"},
		{name: "windows any case", osType: "windows", wantOS: "Windows"},
		{name: "linux with ssh", osType: "LINUX", ssh: true, sshKey: "ssh-ed25519 AAAA", wantOS: "Linux"},
		{name: "linux without ssh", osType: "Linux", errHas: "--ssh-enabled and --ssh-key"},
		{name: "linux without key", osType: "Linux", ssh: true, errHas: "--ssh-enabled and --ssh-key"},
		{name: "unknown os", osType: "macos", errHas: "expected Windows or Linux"},
		{name: "prewarm windows", osType: "Windows", prewarm: true, wantOS: "Windows"},
		{name: "prewarm default os", prewarm: true},
		{name: "prewarm linux", osType: "Linux", prewarm: true, ssh: true, sshKey: "k", errHas: "not available for Linux"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validateDebugSeatPlacement(tt.osType, tt.prewarm, tt.ssh, tt.sshKey)
			if tt.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errHas) {
					t.Fatalf("err = %v, want one containing %q", err, tt.errHas)
				}
				return
			}
			if err != nil || got != tt.wantOS {
				t.Fatalf("got %q, %v; want %q", got, err, tt.wantOS)
			}
		})
	}
}

func TestCreateAndExtendDebugSeatAreNotReplayed(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(status)
		}))
		c := newDebugSeat(srv.URL, "k", "o", http.DefaultClient)

		if _, err := c.createDebugSeat(context.Background(), createDebugSeatReq{Name: "a"}); err == nil {
			t.Errorf("create on %d: want an error", status)
		}
		if _, err := c.updateDebugSeat(context.Background(), "gdn-1", updateDebugSeatReq{}); err == nil {
			t.Errorf("update on %d: want an error", status)
		}
		if calls.Load() != 2 {
			t.Errorf("status %d: server saw %d requests, want 1 create and 1 update", status, calls.Load())
		}
		srv.Close()
	}
}

func TestCreateDebugSeatRetriesTooManyRequests(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if calls.Load() == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		writeJSON(w, `{"id":"gdn-1","status":"PROVISIONING"}`)
	}))
	defer srv.Close()

	c := newDebugSeat(srv.URL, "k", "o", http.DefaultClient)
	resp, err := c.createDebugSeat(context.Background(), createDebugSeatReq{Name: "a"})
	if err != nil {
		t.Fatalf("createDebugSeat: %v", err)
	}
	if calls.Load() != 2 || resp.ID != "gdn-1" {
		t.Errorf("calls = %d, resp = %+v; want a retry after the 429", calls.Load(), resp)
	}
}

func TestDebugSeatViewKeepsLaunchConfig(t *testing.T) {
	var seat debugSeat
	if err := json.Unmarshal([]byte(`{"id":"gdn-1","name":"a","status":"READY","launchConfig":{"preset":"fast"}}`), &seat); err != nil {
		t.Fatal(err)
	}
	view, err := buildDebugSeatView(seat, false, false, "")
	if err != nil {
		t.Fatalf("buildDebugSeatView: %v", err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"launch_config":{"preset":"fast"}`) {
		t.Errorf("view JSON = %s", raw)
	}
	out := captureStdout(t, func() { printDebugSeatDetail(view) })
	if !strings.Contains(out, `Launch config: {"preset":"fast"}`) {
		t.Errorf("detail output missing launch config:\n%s", out)
	}
}

func TestCreateDebugSeatNetworkErrorIsNotReplayed(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("server cannot hijack the connection")
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
	}))
	defer srv.Close()

	c := newDebugSeat(srv.URL, "k", "o", srv.Client())
	if _, err := c.createDebugSeat(context.Background(), createDebugSeatReq{Name: "a"}); err == nil {
		t.Fatal("want an error when the connection drops")
	}
	if calls.Load() != 1 {
		t.Errorf("server saw %d requests, want 1", calls.Load())
	}
}
