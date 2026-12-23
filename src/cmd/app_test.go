// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The app list payload embeds only the current version, so version_count must
// come from the server's versionCount field — len(Versions) is at most 1.
func TestPrintAppListUsesServerVersionCount(t *testing.T) {
	apps := []gdnApp{{
		ID:               "app-1",
		Name:             "My App",
		DefaultVersionID: "ver-2",
		VersionCount:     2,
		Versions:         []gdnVersion{{ID: "ver-2", VersionName: "1.1.0"}},
	}}
	var err error
	out := captureStdout(t, func() { err = printAppList(apps, true, false) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"version_count": 2`, `"default_version_id": "ver-2"`, `"default_version_name": "1.1.0"`} {
		if !strings.Contains(out, want) {
			t.Errorf("JSON output missing %s:\n%s", want, out)
		}
	}
}

func TestPrintAppListHumanShowsCurrentVersionName(t *testing.T) {
	apps := []gdnApp{
		{ID: "app-1", Name: "My App", DefaultVersionID: "ver-2", VersionCount: 2, Versions: []gdnVersion{{ID: "ver-2", VersionName: "1.1.0"}}},
		{ID: "app-2", Name: "No Default", VersionCount: 1},
	}
	var err error
	out := captureStdout(t, func() { err = printAppList(apps, false, false) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- My App (app-1, default 1.1.0 (ver-2))") {
		t.Errorf("human output should name the embedded current version:\n%s", out)
	}
	if !strings.Contains(out, "- No Default (app-2)\n") {
		t.Errorf("app without a default version should print plainly:\n%s", out)
	}
}

// The JSON version list carries each version's metadata and marks exactly the
// default version with both is_default and is_production.
func TestPrintVersionListJSON(t *testing.T) {
	versions := []gdnVersion{
		{ID: "ver-1", VersionName: "1.0.0"},
		{ID: "ver-2", VersionName: "1.1.0", Status: "READY"},
	}
	var err error
	out := captureStdout(t, func() { err = printVersionList("app-1", versions, "ver-2", true) })
	if err != nil {
		t.Fatal(err)
	}
	var items []struct {
		ID           string `json:"id"`
		VersionName  string `json:"version_name"`
		Status       string `json:"status"`
		IsDefault    *bool  `json:"is_default"`
		IsProduction *bool  `json:"is_production"`
	}
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if len(items) != 2 {
		t.Fatalf("items = %+v, want 2 versions", items)
	}
	if items[0].ID != "ver-1" || items[0].VersionName != "1.0.0" {
		t.Errorf("ver-1 = %+v, want the 1.0.0 entry", items[0])
	}
	if items[1].ID != "ver-2" || items[1].Status != "READY" {
		t.Errorf("ver-2 = %+v, want the READY entry", items[1])
	}
	for i, item := range items {
		want := i == 1
		if item.IsDefault == nil || *item.IsDefault != want || item.IsProduction == nil || *item.IsProduction != want {
			t.Errorf("%s must have both is_default and is_production set to %t:\n%s", item.ID, want, out)
		}
	}
}

func TestPrintVersionListHumanMarksDefault(t *testing.T) {
	versions := []gdnVersion{
		{ID: "ver-1", VersionName: "1.0.0"},
		{ID: "ver-2", VersionName: "1.1.0", Status: "READY"},
	}
	var err error
	out := captureStdout(t, func() { err = printVersionList("app-1", versions, "ver-2", false) })
	if err != nil {
		t.Fatal(err)
	}
	want := "2 version(s) for app app-1:\n  1.0.0 (ver-1) cache: ON_DEMAND\n* 1.1.0 (ver-2) [READY] cache: ON_DEMAND\n\n* = default version\n"
	if out != want {
		t.Errorf("version list = %q, want %q", out, want)
	}
}

func TestListVersionsCommand(t *testing.T) {
	for _, output := range []string{"human", "json"} {
		t.Run(output, func(t *testing.T) {
			s := &cachePolicyServer{responses: []func(http.ResponseWriter){
				respondJSON(`{"id":"app-1","defaultVersionId":"ver-2","versions":[{"id":"ver-2"}]}`),
				respondJSON(`{"versions":[{"id":"ver-1","versionName":"1.0.0"},{"id":"ver-2","versionName":"1.1.0","status":"READY"}]}`),
			}}
			srv := newTLSTestServer(s)
			defer srv.Close()
			t.Setenv("NGC_API_KEY", "k")
			t.Setenv("NGC_BASE_URL", srv.URL)

			args := []string{"app", "version", "list", "--app-id", "app-1", "--org", "o"}
			if output == "json" {
				args = append(args, "--json")
			}
			root := newRootCommand()
			root.SetArgs(args)
			var err error
			stdout, stderr := captureOutput(t, func() { err = root.Execute() })
			if err != nil || stderr != "" {
				t.Fatalf("list versions: error = %v, stderr = %q", err, stderr)
			}
			wantRequests := []recordedRequest{
				{method: http.MethodGet, path: "/v2/orgs/o/gdn/apps/app-1"},
				{method: http.MethodGet, path: "/v2/orgs/o/gdn/apps/app-1/versions"},
			}
			if got := s.recorded(); !slices.Equal(got, wantRequests) {
				t.Errorf("requests = %+v, want %+v", got, wantRequests)
			}

			if output == "json" {
				var items []versionListItem
				if err := json.Unmarshal([]byte(stdout), &items); err != nil {
					t.Fatalf("invalid JSON: %v\n%s", err, stdout)
				}
				if len(items) != 2 || items[0].ID != "ver-1" || items[0].IsDefault || items[0].IsProduction ||
					items[1].ID != "ver-2" || !items[1].IsDefault || !items[1].IsProduction {
					t.Errorf("expected only ver-2 to be marked as the default:\n%s", stdout)
				}
			} else {
				for _, want := range []string{"\n  1.0.0 (ver-1)", "\n* 1.1.0 (ver-2) [READY]", "\n* = default version\n"} {
					if !strings.Contains(stdout, want) {
						t.Errorf("stdout missing %q:\n%s", want, stdout)
					}
				}
			}
		})
	}
}

func TestSetDefaultVersionCommands(t *testing.T) {
	for _, tc := range []struct {
		name      string
		command   string
		asJSON    bool
		warning   string
		unknown   bool
		wantHuman string
	}{
		{name: "human", command: "app version set-default", wantHuman: "Set default version of app app-1 to ver-2\n"},
		{name: "json", command: "app version set-default", asJSON: true},
		{name: "set-production", command: "app set-production", asJSON: true, warning: "app set-production"},
		{name: "legacy human", command: "app set-production", warning: "app set-production", wantHuman: "Set production version of app app-1 to ver-2\n"},
		{name: "promote", command: "app promote", asJSON: true, warning: "app promote"},
		{name: "unknown version", command: "app version set-default", unknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &cachePolicyServer{responses: []func(http.ResponseWriter){
				respondJSON(`{"versions":[{"id":"ver-1"},{"id":"ver-2"}]}`),
				respondJSON(`{"id":"app-1"}`),
			}}
			srv := newTLSTestServer(s)
			defer srv.Close()
			t.Setenv("NGC_API_KEY", "k")
			t.Setenv("NGC_BASE_URL", srv.URL)

			versionID := "ver-2"
			if tc.unknown {
				versionID = "missing"
			}
			args := append(strings.Fields(tc.command), "--app-id", "app-1", "--version-id", versionID, "--org", "o")
			if tc.asJSON {
				args = append(args, "--json")
			}
			root := newRootCommand()
			root.SetArgs(args)
			var err error
			stdout, stderr := captureOutput(t, func() { err = root.Execute() })

			wantRequests := []recordedRequest{
				{method: http.MethodGet, path: "/v2/orgs/o/gdn/apps/app-1/versions"},
			}
			if tc.unknown {
				if err == nil || !strings.Contains(err.Error(), `version "missing" not found on app app-1`) {
					t.Errorf("error = %v, want unknown-version error", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				wantRequests = append(wantRequests, recordedRequest{
					method: http.MethodPatch, path: "/v2/orgs/o/gdn/apps/app-1", body: `{"defaultVersionId":"ver-2"}`,
				})
			}
			if got := s.recorded(); !slices.Equal(got, wantRequests) {
				t.Errorf("requests = %+v, want %+v", got, wantRequests)
			}

			if tc.asJSON {
				var result map[string]string
				want := map[string]string{"app_id": "app-1", "default_version_id": "ver-2"}
				if err := json.Unmarshal([]byte(stdout), &result); err != nil || !maps.Equal(result, want) {
					t.Errorf("stdout = %q, want JSON %v", stdout, want)
				}
			} else if stdout != tc.wantHuman {
				t.Errorf("stdout = %q, want %q", stdout, tc.wantHuman)
			}
			wantWarning := ""
			if tc.warning != "" {
				wantWarning = "warning: \"" + tc.warning + "\" is deprecated; use \"gdn app version set-default\" instead\n"
			}
			if stderr != wantWarning {
				t.Errorf("stderr = %q, want %q", stderr, wantWarning)
			}
		})
	}
}

func TestSetDefaultVersionRejectsUnexpectedArgument(t *testing.T) {
	s := &cachePolicyServer{}
	srv := newTLSTestServer(s)
	defer srv.Close()
	t.Setenv("NGC_API_KEY", "k")
	t.Setenv("NGC_BASE_URL", srv.URL)

	root := newRootCommand()
	root.SetArgs([]string{"app", "version", "set-default", "--org", "o", "--app-id", "app-1", "--version-id", "ver-2", "oops", "--dry-run"})
	var err error
	stdout, stderr := captureOutput(t, func() { err = root.Execute() })
	if err != errUsageShown || !strings.Contains(stderr, `error: unexpected argument "oops"`) {
		t.Errorf("error = %v, stderr = %q, want unexpected argument usage error", err, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if got := s.recorded(); len(got) != 0 {
		t.Errorf("requests = %+v, want none", got)
	}
}

func TestSetDefaultVersionDryRun(t *testing.T) {
	s := &cachePolicyServer{}
	srv := newTLSTestServer(s)
	defer srv.Close()
	t.Setenv("NGC_API_KEY", "k")
	t.Setenv("NGC_BASE_URL", srv.URL)

	const legacyDryRun = "[dry-run] would set production (default) version of app app-1 to ver-2\n"
	for _, tc := range []struct {
		command    string
		wantStdout string
		wantStderr string
	}{
		{command: "app version set-default", wantStdout: "[dry-run] would set default version of app app-1 to ver-2\n"},
		{command: "app set-production", wantStdout: legacyDryRun, wantStderr: "warning: \"app set-production\" is deprecated; use \"gdn app version set-default\" instead\n"},
		{command: "app promote", wantStdout: legacyDryRun, wantStderr: "warning: \"app promote\" is deprecated; use \"gdn app version set-default\" instead\n"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			root := newRootCommand()
			root.SetArgs(append(strings.Fields(tc.command), "--app-id", "app-1", "--version-id", "ver-2", "--org", "o", "--dry-run"))
			var err error
			stdout, stderr := captureOutput(t, func() { err = root.Execute() })
			if err != nil {
				t.Fatal(err)
			}
			if stdout != tc.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout, tc.wantStdout)
			}
			if stderr != tc.wantStderr {
				t.Errorf("stderr = %q, want %q", stderr, tc.wantStderr)
			}
		})
	}
	if got := s.recorded(); len(got) != 0 {
		t.Errorf("requests = %+v, want none", got)
	}
}

func TestDeprecatedSetDefaultVersionHelp(t *testing.T) {
	for _, command := range []string{"set-production", "promote"} {
		t.Run(command, func(t *testing.T) {
			root := newRootCommand()
			root.SetArgs([]string{"app", command, "--help"})
			var err error
			stdout, stderr := captureOutput(t, func() { err = root.Execute() })
			if err != nil {
				t.Fatal(err)
			}
			got := stdout + stderr
			for _, want := range []string{
				"warning: \"app " + command + "\" is deprecated",
				"Usage: gdn app version set-default",
				"gdn app version set-default --app-id <id> --version-id <ver>",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("help missing %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestAddVersionJSONLogsDefaultVersionHint(t *testing.T) {
	s := &cachePolicyServer{responses: []func(http.ResponseWriter){
		respondJSON(`{"id":"ver-2","status":"READY"}`),
	}}
	srv := newTLSTestServer(s)
	defer srv.Close()
	t.Setenv("NGC_API_KEY", "k")
	t.Setenv("NGC_BASE_URL", srv.URL)

	root := newRootCommand()
	root.SetArgs([]string{
		"app", "version", "add", "--app-id", "app-1", "--org", "o", "--version", "1.1.0",
		"--resource", "my-app:1.1.0", "--exec-path", "app.exe", "--json",
	})
	var err error
	stdout, stderr := captureOutput(t, func() { err = root.Execute() })
	if err != nil {
		t.Fatal(err)
	}
	var result commandOutput
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.AppID != "app-1" || result.VersionID != "ver-2" {
		t.Errorf("stdout = %q, want JSON for app-1 and ver-2", stdout)
	}
	if want := `default version unchanged; run "gdn app version set-default --app-id app-1 --version-id ver-2" to make it the default`; !strings.Contains(stderr, want) {
		t.Errorf("stderr missing %q:\n%s", want, stderr)
	}
	if got := s.recorded(); len(got) != 1 || got[0].method != http.MethodPost || got[0].path != "/v2/orgs/o/gdn/apps/app-1/versions" {
		t.Errorf("requests = %+v, want only the create version request", got)
	}
}

func intPtr(n int) *int { return &n }

func TestPrintAppListJSONCarriesReservations(t *testing.T) {
	apps := []gdnApp{
		{
			ID: "app-1", Name: "Reserved",
			ReservationCount: intPtr(2),
			Reserved:         &reservedEntries{InstanceNames: []string{"NVIDIA L48"}, CoverageAreas: []string{"us-north-east"}},
		},
		{ID: "app-2", Name: "None", ReservationCount: intPtr(0), Reserved: &reservedEntries{}},
		{ID: "app-3", Name: "Unknown"},
	}
	var err error
	out := captureStdout(t, func() { err = printAppList(apps, true, false) })
	if err != nil {
		t.Fatal(err)
	}
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	for _, key := range []string{"reservation_count", "reserved"} {
		if v, ok := raw[2][key]; ok {
			t.Errorf("unknown reservations must omit %s, got %s", key, v)
		}
	}
	var emptyReserved map[string]json.RawMessage
	if err := json.Unmarshal(raw[1]["reserved"], &emptyReserved); err != nil {
		t.Fatalf("reserved of the application without reservations: %v", err)
	}
	for _, key := range []string{"instance_names", "coverage_areas"} {
		if got := string(emptyReserved[key]); got != "[]" {
			t.Errorf("%s = %s, want []", key, got)
		}
	}
	var items []appListItem
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if items[0].ReservationCount == nil || *items[0].ReservationCount != 2 {
		t.Errorf("reservation_count = %v, want 2", items[0].ReservationCount)
	}
	if got := items[0].Reserved; got == nil || len(got.InstanceNames) != 1 || got.CoverageAreas[0] != "us-north-east" {
		t.Errorf("reserved = %+v", got)
	}
	if items[1].ReservationCount == nil || *items[1].ReservationCount != 0 {
		t.Errorf("a count of 0 must be kept, got %v", items[1].ReservationCount)
	}
	if items[1].Reserved == nil {
		t.Error("empty reserved lists must stay present")
	}
	if items[2].ReservationCount != nil || items[2].Reserved != nil {
		t.Errorf("unknown reservations must be omitted, got %+v", items[2])
	}
}

func TestPrintAppListHumanShowsReservations(t *testing.T) {
	apps := []gdnApp{
		{
			ID: "app-1", Name: "Reserved",
			ReservationCount: intPtr(2),
			Reserved:         &reservedEntries{InstanceNames: []string{"NVIDIA L48", "NVIDIA L40"}, CoverageAreas: []string{"us-north-east"}},
		},
		{ID: "app-2", Name: "None", ReservationCount: intPtr(0), Reserved: &reservedEntries{}},
		{ID: "app-3", Name: "Unknown"},
	}
	var err error
	out := captureStdout(t, func() { err = printAppList(apps, false, false) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"reservations: 2 bound; reserved instances NVIDIA L48, NVIDIA L40; reserved coverage areas us-north-east\n",
		"reservations: 0 bound\n",
		"reservations: unknown\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("human output missing %q:\n%s", want, out)
		}
	}
}

func TestPrintAppListNamesOnlyIgnoresReservations(t *testing.T) {
	apps := []gdnApp{{ID: "app-1", Name: "Reserved", ReservationCount: intPtr(1)}}
	var err error
	out := captureStdout(t, func() { err = printAppList(apps, false, true) })
	if err != nil {
		t.Fatal(err)
	}
	if out != "Reserved\n" {
		t.Errorf("names-only output = %q", out)
	}
}

func TestGdnAppDecodesReservationFields(t *testing.T) {
	var app gdnApp
	raw := `{"id":"a","reservationCount":0,"reserved":{"instanceNames":[],"coverageAreas":["us-north-east"]}}`
	if err := json.Unmarshal([]byte(raw), &app); err != nil {
		t.Fatal(err)
	}
	if app.ReservationCount == nil || *app.ReservationCount != 0 || app.Reserved == nil {
		t.Fatalf("decoded %+v", app)
	}
	var absent gdnApp
	if err := json.Unmarshal([]byte(`{"id":"a"}`), &absent); err != nil {
		t.Fatal(err)
	}
	if absent.ReservationCount != nil || absent.Reserved != nil {
		t.Errorf("absent fields must decode to nil, got %+v", absent)
	}
}

func TestReservationSummaryNamesEachUnknownField(t *testing.T) {
	for _, tc := range []struct {
		name string
		app  gdnApp
		want string
	}{
		{"both absent", gdnApp{}, "unknown"},
		{"count only", gdnApp{ReservationCount: intPtr(0)}, "0 bound; reserved entries unknown"},
		{"reserved only", gdnApp{Reserved: &reservedEntries{}}, "bound count unknown"},
		{"both present and empty", gdnApp{ReservationCount: intPtr(0), Reserved: &reservedEntries{}}, "0 bound"},
	} {
		if got := reservationSummary(&tc.app); got != tc.want {
			t.Errorf("%s: summary = %q, want %q", tc.name, got, tc.want)
		}
	}
}
