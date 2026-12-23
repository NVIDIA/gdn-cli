// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// rdpConnectionTarget is what --rdp-file / --rdp-connect need out of a debug
// seat: the RDP endpoint and the login username DAS assigned it. This is
// deliberately separate from the (encrypted) RDP password: a .rdp file never
// embeds the password in cleartext, matching the web portal
// (src/lib/debug-seats/rdp-utils.ts) — so neither flag requires
// --show-password.
type rdpConnectionTarget struct {
	accessIP string
	rdpPort  int
	username string
	zone     string
	seatID   string
}

// rdpTargetFromSeat extracts the RDP connection target from a seat, erroring
// clearly if the seat has no RDP connection info yet (e.g. still
// provisioning) rather than writing a useless file or URI.
func rdpTargetFromSeat(seat debugSeat) (rdpConnectionTarget, error) {
	if seat.Connection == nil || seat.Connection.AccessIP == "" || seat.Connection.RDPPort == 0 {
		return rdpConnectionTarget{}, fmt.Errorf("seat %s has no RDP connection details yet (it may still be provisioning)", seat.ID)
	}
	if len(seat.Connection.RdpCredentials) == 0 || seat.Connection.RdpCredentials[0].User == "" {
		return rdpConnectionTarget{}, fmt.Errorf("seat %s has no RDP username available yet", seat.ID)
	}
	return rdpConnectionTarget{
		accessIP: seat.Connection.AccessIP,
		rdpPort:  seat.Connection.RDPPort,
		username: seat.Connection.RdpCredentials[0].User,
		zone:     seat.Zone,
		seatID:   seat.ID,
	}, nil
}

// buildRdpFileContents mirrors the web portal's .rdp file exactly
// (src/lib/debug-seats/rdp-utils.ts buildRdpFileContents): CRLF line endings
// (required by mstsc / Microsoft Remote Desktop), no password field, and the
// same Windows-only username-prefix and drive-redirect quirks.
func buildRdpFileContents(t rdpConnectionTarget, includeDriveRedirect bool) string {
	ip := stripCtrl(strings.TrimSpace(t.accessIP))
	port := stripCtrl(strconv.Itoa(t.rdpPort))
	user := stripCtrl(strings.TrimSpace(t.username))
	// Prefix a bare username with \\ on Windows so it is passed through to the
	// remote login screen as-is instead of being resolved against the
	// connecting machine's AD/AAD domain. See rdp-utils.ts for the same note.
	rdpUser := user
	if includeDriveRedirect && !strings.Contains(user, `\`) {
		rdpUser = `\\` + user
	}
	lines := []string{
		"full address:s:" + ip + ":" + port,
		"username:s:" + rdpUser,
	}
	if includeDriveRedirect {
		lines = append(lines, "drivestoredirect:s:C:")
	}
	lines = append(lines, "")
	return strings.Join(lines, "\r\n")
}

// buildRdpFilename mirrors rdp-utils.ts buildRdpFilename.
func buildRdpFilename(t rdpConnectionTarget) string {
	return fmt.Sprintf("RDP_%s_%s_%s.rdp", sanitizeForFilename(t.zone), sanitizeForFilename(t.seatID), sanitizeForFilename(t.username))
}

// buildRdpLaunchURI mirrors rdp-utils.ts buildRdpLaunchUri: an `rdp:` (no
// `//`) custom URI that Microsoft Remote Desktop registers on macOS/iOS/
// Android. Windows does not reliably intercept this scheme, so callers should
// prefer the .rdp file there — see runGetDebugSeat's --rdp-connect handling.
func buildRdpLaunchURI(t rdpConnectionTarget) string {
	ip := stripCtrl(strings.TrimSpace(t.accessIP))
	full := "full%20address=s:" + ip + ":" + strconv.Itoa(t.rdpPort)
	user := stripCtrl(strings.TrimSpace(t.username))
	if user == "" {
		return "rdp:" + full
	}
	return "rdp:" + full + "&username=" + url.QueryEscape("s:"+user)
}

// stripCtrl removes ASCII control characters (C0 range plus DEL) so a
// backend-provided field can't inject a stray CR/LF into the .rdp file or
// otherwise smuggle a directive. Mirrors rdp-utils.ts stripCtrl.
func stripCtrl(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r > 0x1f && r != 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sanitizeForFilename keeps only ASCII letters, digits, '.', '_' and '-'. A
// backend value can then form neither a directory-like component nor a
// character that cmd.exe parses, such as '&' or '%', when the file is opened
// on Windows.
func sanitizeForFilename(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return -1
	}, s)
}

// writeRdpFile writes a .rdp file for t to path, or to buildRdpFilename(t) in
// the current directory when path is "".
func writeRdpFile(t rdpConnectionTarget, path string) (string, error) {
	if path == "" {
		path = buildRdpFilename(t)
	}
	includeDriveRedirect := runtime.GOOS == "windows"
	if err := os.WriteFile(path, []byte(buildRdpFileContents(t, includeDriveRedirect)), 0o600); err != nil {
		return "", fmt.Errorf("write RDP file %q: %w", path, err)
	}
	return path, nil
}

// launchRdpConnection opens a local RDP client for t. On Windows the `rdp:`
// scheme is not reliably registered, so it writes a .rdp file to the OS temp
// directory and opens that instead (relying on the .rdp file association,
// same fallback the web portal uses); elsewhere it opens the `rdp:` URI
// directly, letting Microsoft Remote Desktop's registered handler take over.
func launchRdpConnection(t rdpConnectionTarget) error {
	if runtime.GOOS == "windows" {
		path := filepath.Join(os.TempDir(), buildRdpFilename(t))
		if _, err := writeRdpFile(t, path); err != nil {
			return err
		}
		return openWindowsFile(path)
	}
	return openBrowser(buildRdpLaunchURI(t))
}
