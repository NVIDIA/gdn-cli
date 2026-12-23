// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRdpTargetFromSeat(t *testing.T) {
	seat := debugSeat{
		ID:   "gdn-1",
		Zone: "zone-a",
		Connection: &debugSeatConnection{
			AccessIP:       "192.0.2.10",
			RDPPort:        3389,
			RdpCredentials: []debugSeatRdpCredential{{User: "developer", Password: "encrypted"}},
		},
	}
	target, err := rdpTargetFromSeat(seat)
	if err != nil {
		t.Fatalf("rdpTargetFromSeat: %v", err)
	}
	if target.accessIP != "192.0.2.10" || target.rdpPort != 3389 || target.username != "developer" {
		t.Errorf("target = %+v", target)
	}

	// No connection yet -- must fail clearly instead of writing garbage.
	if _, err := rdpTargetFromSeat(debugSeat{ID: "gdn-2"}); err == nil {
		t.Error("expected error for seat with no connection")
	}
	// Connection present but no RDP credentials yet.
	if _, err := rdpTargetFromSeat(debugSeat{
		ID:         "gdn-3",
		Connection: &debugSeatConnection{AccessIP: "10.0.0.1", RDPPort: 3389},
	}); err == nil {
		t.Error("expected error for seat with no RDP username")
	}
}

func TestBuildRdpFileContentsMatchesPortalFormat(t *testing.T) {
	target := rdpConnectionTarget{accessIP: "192.0.2.10", rdpPort: 3389, username: "developer"}

	got := buildRdpFileContents(target, false)
	want := "full address:s:192.0.2.10:3389\r\nusername:s:developer\r\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// No password field, ever -- a .rdp file must never carry the password
	// in the clear.
	if strings.Contains(strings.ToLower(got), "password") {
		t.Error("RDP file contents must not include a password field")
	}
}

func TestBuildRdpFileContentsWindowsQuirks(t *testing.T) {
	target := rdpConnectionTarget{accessIP: "192.0.2.10", rdpPort: 3389, username: "developer"}
	got := buildRdpFileContents(target, true)
	want := "full address:s:192.0.2.10:3389\r\nusername:s:\\\\developer\r\ndrivestoredirect:s:C:\r\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// A username that already carries a domain backslash is left alone.
	domainTarget := rdpConnectionTarget{accessIP: "192.0.2.10", rdpPort: 3389, username: `CORP\developer`}
	got = buildRdpFileContents(domainTarget, true)
	if !strings.Contains(got, `username:s:CORP\developer`) {
		t.Errorf("got %q, want unmodified domain-qualified username", got)
	}
}

// TestBuildRdpFileContentsStripsControlChars checks the actual security
// property: a CR/LF embedded in a backend-provided field must not be able to
// start a new .rdp directive line. stripCtrl removes the control characters
// themselves, not the surrounding text, so an injection attempt collapses
// onto the existing line as inert garbage instead of becoming e.g. a real
// "alternate shell:s:cmd.exe" directive on its own line.
func TestBuildRdpFileContentsStripsControlChars(t *testing.T) {
	target := rdpConnectionTarget{accessIP: "192.0.2.10\r\nalternate shell:s:cmd.exe", rdpPort: 3389, username: "developer"}
	got := buildRdpFileContents(target, false)
	lines := strings.Split(strings.TrimRight(got, "\r\n"), "\r\n")
	if len(lines) != 2 {
		t.Fatalf("expected exactly 2 directive lines, got %d: %q", len(lines), got)
	}
	if lines[0] != "full address:s:192.0.2.10alternate shell:s:cmd.exe:3389" {
		t.Errorf("unexpected first line: %q", lines[0])
	}
	if lines[1] != "username:s:developer" {
		t.Errorf("unexpected second line: %q", lines[1])
	}
}

func TestBuildRdpFilename(t *testing.T) {
	target := rdpConnectionTarget{zone: "zone-a", seatID: "gdn-1", username: "developer"}
	if got, want := buildRdpFilename(target), "RDP_zone-a_gdn-1_developer.rdp"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Path separators in backend-provided fields must not escape the filename.
	malicious := rdpConnectionTarget{zone: "../../etc", seatID: "gdn-1", username: "developer"}
	got := buildRdpFilename(malicious)
	if strings.ContainsAny(got, `/\`) {
		t.Errorf("filename %q still contains a path separator", got)
	}

	// Characters cmd.exe parses must not reach the path that `cmd /c start`
	// opens on Windows.
	shell := rdpConnectionTarget{zone: `zone&calc "x"`, seatID: "gdn|1^", username: "dev%PATH%<>()"}
	if got, want := buildRdpFilename(shell), "RDP_zonecalcx_gdn1_devPATH.rdp"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestBuildRdpLaunchURI(t *testing.T) {
	target := rdpConnectionTarget{accessIP: "192.0.2.10", rdpPort: 3389, username: "developer"}
	got := buildRdpLaunchURI(target)
	want := "rdp:full%20address=s:192.0.2.10:3389&username=s%3Adeveloper"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// No username -- still a valid URI, just without the username param.
	anon := rdpConnectionTarget{accessIP: "192.0.2.10", rdpPort: 3389}
	if got := buildRdpLaunchURI(anon); got != "rdp:full%20address=s:192.0.2.10:3389" {
		t.Errorf("got %q", got)
	}
}

func TestWriteRdpFile(t *testing.T) {
	dir := t.TempDir()
	target := rdpConnectionTarget{accessIP: "192.0.2.10", rdpPort: 3389, username: "developer", zone: "zone-a", seatID: "gdn-1"}

	// Explicit path.
	explicit := filepath.Join(dir, "custom.rdp")
	path, err := writeRdpFile(target, explicit)
	if err != nil {
		t.Fatalf("writeRdpFile: %v", err)
	}
	if path != explicit {
		t.Errorf("path = %q, want %q", path, explicit)
	}
	raw, err := os.ReadFile(explicit)
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	if !strings.Contains(string(raw), "full address:s:192.0.2.10:3389") {
		t.Errorf("unexpected contents: %q", raw)
	}

	// Default filename, written into the current directory.
	cwd := t.TempDir()
	restore := chdir(t, cwd)
	defer restore()
	path, err = writeRdpFile(target, "")
	if err != nil {
		t.Fatalf("writeRdpFile (default path): %v", err)
	}
	if path != "RDP_zone-a_gdn-1_developer.rdp" {
		t.Errorf("default path = %q", path)
	}
	if _, err := os.Stat(filepath.Join(cwd, path)); err != nil {
		t.Errorf("default file not written: %v", err)
	}
}

func chdir(t *testing.T, dir string) func() {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	return func() { _ = os.Chdir(old) }
}
