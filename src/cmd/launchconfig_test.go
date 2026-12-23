// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unsetEnvForTest clears keys for the test and restores them afterwards.
func unsetEnvForTest(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

func TestConfigSetStoresLaunchDefaults(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("GDN_CONFIG_FILE", cfgFile)

	if err := runConfigSet([]string{"--org", "my-org", "--session-host", "zone.example.com", "--launch-preset", "custom"}); err != nil {
		t.Fatalf("runConfigSet: %v", err)
	}
	cfg, err := loadCLIConfig(cfgFile)
	if err != nil {
		t.Fatalf("loadCLIConfig: %v", err)
	}
	p := cfg.Orgs["my-org"]
	if p.SessionHost != "zone.example.com" || p.LaunchPreset != "custom" {
		t.Errorf("stored launch defaults = %q, %q", p.SessionHost, p.LaunchPreset)
	}

	// A later set that names neither flag keeps them.
	if err := runConfigSet([]string{"--org", "my-org", "--client-base-url", "https://client.example.com"}); err != nil {
		t.Fatalf("runConfigSet: %v", err)
	}
	cfg, _ = loadCLIConfig(cfgFile)
	if p := cfg.Orgs["my-org"]; p.SessionHost != "zone.example.com" || p.LaunchPreset != "custom" {
		t.Errorf("launch defaults after unrelated set = %q, %q", p.SessionHost, p.LaunchPreset)
	}
}

func TestApplyConfigExportsLaunchDefaults(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("GDN_CONFIG_FILE", cfgFile)
	unsetEnvForTest(t, "NGC_ORG", "NGC_API_KEY", "NGC_BASE_URL", "GDN_BASE_URL", "GDN_CLIENT_URL", "GDN_SESSION_HOST", "GDN_LAUNCH_PRESET")
	if err := writeCLIConfig(cliConfig{Path: cfgFile, Orgs: map[string]orgConfig{
		"my-org": {SessionHost: "zone.example.com", LaunchPreset: "custom"},
	}}); err != nil {
		t.Fatalf("writeCLIConfig: %v", err)
	}

	applyConfig("my-org")
	if got := os.Getenv("GDN_SESSION_HOST"); got != "zone.example.com" {
		t.Errorf("GDN_SESSION_HOST = %q", got)
	}
	if got := os.Getenv("GDN_LAUNCH_PRESET"); got != "custom" {
		t.Errorf("GDN_LAUNCH_PRESET = %q", got)
	}
}

func TestRunLaunchAppUsesLaunchDefaults(t *testing.T) {
	srv := newTLSTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, `{"nonce":"n"}`)
	}))
	defer srv.Close()
	t.Setenv("NGC_API_KEY", "k")
	t.Setenv("GDN_BASE_URL", srv.URL)
	t.Setenv("GDN_CLIENT_URL", "https://client.example.com")
	t.Setenv("GDN_SESSION_HOST", "zone.example.com")
	t.Setenv("GDN_LAUNCH_PRESET", "custom")

	launch := func(extra ...string) url.Values {
		t.Helper()
		var err error
		out := strings.TrimSpace(captureStdout(t, func() {
			err = runLaunchApp(append([]string{"--app-id", "app-1", "--org", "o", "--open=false"}, extra...))
		}))
		if err != nil {
			t.Fatalf("runLaunchApp: %v", err)
		}
		u, err := url.Parse(out)
		if err != nil {
			t.Fatalf("parse launch URL %q: %v", out, err)
		}
		return u.Query()
	}

	q := launch()
	if q.Get("preset") != "custom" || q.Get("session-server-address") != "zone.example.com" {
		t.Errorf("defaults not applied: preset=%q session-server-address=%q", q.Get("preset"), q.Get("session-server-address"))
	}
	q = launch("--preset", "other", "--session-host", "zone2.example.com")
	if q.Get("preset") != "other" || q.Get("session-server-address") != "zone2.example.com" {
		t.Errorf("flags did not override: preset=%q session-server-address=%q", q.Get("preset"), q.Get("session-server-address"))
	}
}

// A launch URL carries several query parameters. On Windows it must reach the
// browser whole, so it is handed to rundll32.exe as one argument and never to
// cmd.exe, which would end the command at the first '&'.
func TestBrowserCommandWindowsKeepsWholeLaunchURL(t *testing.T) {
	t.Setenv("SystemRoot", `D:\Win`)
	launchURL := "https://client.example.com/?application-id=app&nonce=n1&org-name=org&session-server-address=prod.example.com"

	name, args := browserCommand("windows", launchURL)

	if name != `D:\Win\System32\rundll32.exe` {
		t.Errorf("program = %q, want rundll32.exe under %%SystemRoot%%\\System32", name)
	}
	want := []string{"url.dll,FileProtocolHandler", launchURL}
	if !slices.Equal(args, want) {
		t.Errorf("args = %q, want %q", args, want)
	}
}

func TestBrowserCommandDarwinUsesOpen(t *testing.T) {
	launchURL := "https://client.example.com/?a=1&nonce=n1"
	name, args := browserCommand("darwin", launchURL)
	if name != "open" || !slices.Equal(args, []string{launchURL}) {
		t.Errorf("got %q %q, want open [%q]", name, args, launchURL)
	}
}

// The .rdp file sits under the user's temp directory, whose path can hold '&'
// or spaces. The whole path must be one quoted argument to start, after the
// empty window title.
func TestWindowsStartFileCmdLineQuotesPath(t *testing.T) {
	path := `C:\Users\A&B C\AppData\Local\Temp\RDP_zone_seat_user.rdp`
	got := windowsStartFileCmdLine(`C:\Windows\System32\cmd.exe`, path)
	want := `"C:\Windows\System32\cmd.exe" /d /v:off /c start "" "C:\Users\A&B C\AppData\Local\Temp\RDP_zone_seat_user.rdp"`
	if got != want {
		t.Errorf("command line =\n  %s\nwant\n  %s", got, want)
	}
}
