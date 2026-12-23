// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	josejwe "github.com/go-jose/go-jose/v4"
)

// newDebugSeatCommandServer serves one debug-seat response and points the
// command-level client at it with throwaway credentials and config.
func newDebugSeatCommandServer(t *testing.T, status int, body string, gotBody *map[string]any) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotBody != nil {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, gotBody)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GDN_CONFIG_FILE", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("NGC_BASE_URL", srv.URL)
	t.Setenv("NGC_API_KEY", "k")
}

func createDebugSeatArgs(extra ...string) []string {
	return append([]string{
		"--org", "o", "--name", "seat-1", "--coverage-area", "us-west",
		"--instance-type", "l40s", "--app-version", "app-1:1.0.0",
	}, extra...)
}

func TestCreateWindowsDebugSeatStoresRdpKey(t *testing.T) {
	var gotBody map[string]any
	// streamLookupId differs from id only to show the seat id is read from id.
	newDebugSeatCommandServer(t, http.StatusOK, `{"id":"gdn-win","streamLookupId":"deprecated-win","status":"PROVISIONING"}`, &gotBody)

	var err error
	stdout := captureStdout(t, func() { err = runCreateDebugSeat(createDebugSeatArgs()) })
	if err != nil {
		t.Fatalf("runCreateDebugSeat: %v", err)
	}
	if !strings.Contains(stdout, "RDP private key stored") {
		t.Errorf("stdout missing RDP key hint:\n%s", stdout)
	}
	if !strings.Contains(stdout, "Seat id: gdn-win") {
		t.Errorf("stdout missing seat id from id:\n%s", stdout)
	}
	path, err := debugSeatKeyPath("gdn-win")
	if err != nil {
		t.Fatalf("debugSeatKeyPath: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("RDP key not stored: %v", err)
	}
	if gotBody["passwordKey"] == "" || gotBody["passwordKey"] == nil {
		t.Errorf("request carried no passwordKey: %v", gotBody)
	}
}

func TestCreateLinuxDebugSeatStoresNoRdpKey(t *testing.T) {
	var gotBody map[string]any
	newDebugSeatCommandServer(t, http.StatusOK, `{"id":"gdn-linux","status":"PROVISIONING"}`, &gotBody)

	var err error
	stdout := captureStdout(t, func() {
		err = runCreateDebugSeat(createDebugSeatArgs("--os-type", "Linux", "--ssh-enabled", "--ssh-key", "ssh-ed25519 AAAA"))
	})
	if err != nil {
		t.Fatalf("runCreateDebugSeat: %v", err)
	}
	if strings.Contains(stdout, "RDP") || strings.Contains(stdout, "--show-password") {
		t.Errorf("Linux create mentions RDP:\n%s", stdout)
	}
	path, err := debugSeatKeyPath("gdn-linux")
	if err != nil {
		t.Fatalf("debugSeatKeyPath: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("RDP key stored for a Linux seat (stat err = %v)", err)
	}
	// The service requires a passwordKey for every create, Linux included.
	if gotBody["passwordKey"] == "" || gotBody["passwordKey"] == nil {
		t.Errorf("request carried no passwordKey: %v", gotBody)
	}
}

func TestUpdateDebugSeatAllowClientIPReportsIPAndPortHint(t *testing.T) {
	newDebugSeatCommandServer(t, http.StatusOK, `{"id":"gdn-1","userIp":"203.0.113.7"}`, nil)

	var err error
	stdout := captureStdout(t, func() {
		err = runUpdateDebugSeat([]string{"--org", "o", "--seat-id", "gdn-1", "--allow-client-ip"})
	})
	if err != nil {
		t.Fatalf("runUpdateDebugSeat: %v", err)
	}
	for _, want := range []string{"Allowed client IP: 203.0.113.7", `gdn debug-seat get --seat-id gdn-1`, "--rdp-file"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, stdout)
		}
	}
}

func TestUpdateDebugSeatExtendByOmitsAllowlistOutput(t *testing.T) {
	newDebugSeatCommandServer(t, http.StatusOK, `{"id":"gdn-1","expiresAt":"2026-11-10T20:00:00Z"}`, nil)

	var err error
	stdout, stderr := captureOutput(t, func() {
		err = runUpdateDebugSeat([]string{"--org", "o", "--seat-id", "gdn-1", "--extend-by", "7200"})
	})
	if err != nil {
		t.Fatalf("runUpdateDebugSeat: %v", err)
	}
	if !strings.Contains(stdout, "Expires: 2026-11-10T20:00:00Z") {
		t.Errorf("stdout missing expiry:\n%s", stdout)
	}
	if strings.Contains(stdout, "Allowed client IP") || strings.Contains(stdout, "ports can change") {
		t.Errorf("extend-only update printed allowlist output:\n%s", stdout)
	}
	if strings.Contains(stderr, "rounded up") {
		t.Errorf("whole-hour --extend-by warned about rounding:\n%s", stderr)
	}
}

func TestUpdateDebugSeatExtendByWarnsWhenRounded(t *testing.T) {
	var err error
	_, stderr := captureOutput(t, func() {
		err = runUpdateDebugSeat([]string{"--org", "o", "--seat-id", "gdn-1", "--extend-by", "1800", "--dry-run"})
	})
	if err != nil {
		t.Fatalf("runUpdateDebugSeat: %v", err)
	}
	if !strings.Contains(stderr, "--extend-by 1800 is rounded up to 1h") {
		t.Errorf("stderr missing rounding warning:\n%s", stderr)
	}
}

func TestDeleteDebugSeatReportsProgress(t *testing.T) {
	newDebugSeatCommandServer(t, http.StatusNoContent, "", nil)

	var err error
	stdout, stderr := captureOutput(t, func() {
		err = runDeleteDebugSeat([]string{"--org", "o", "--seat-id", "gdn-1", "--yes"})
	})
	if err != nil {
		t.Fatalf("runDeleteDebugSeat: %v", err)
	}
	if !strings.Contains(stderr, "Deleting debug seat gdn-1") {
		t.Errorf("stderr missing progress line:\n%s", stderr)
	}
	if !strings.Contains(stdout, "Deleted debug seat gdn-1") {
		t.Errorf("stdout missing result:\n%s", stdout)
	}
}

const readyWindowsSeatJSON = `{"id":"gdn-1","name":"seat-1","status":"READY","zone":"zone-a",` +
	`"connection":{"accessIp":"192.0.2.10","rdpPort":3389,"rdpCredentials":[{"user":"developer","password":"ENCRYPTED"}]}}`

func TestGetDebugSeatJSONWithRdpFileKeepsStdoutJSON(t *testing.T) {
	newDebugSeatCommandServer(t, http.StatusOK, readyWindowsSeatJSON, nil)
	rdpPath := filepath.Join(t.TempDir(), "seat.rdp")

	var err error
	stdout, stderr := captureOutput(t, func() {
		err = runGetDebugSeat([]string{"--org", "o", "--seat-id", "gdn-1", "--json", "--rdp-file", "--rdp-file-path", rdpPath})
	})
	if err != nil {
		t.Fatalf("runGetDebugSeat: %v", err)
	}
	var view map[string]any
	if err := json.Unmarshal([]byte(stdout), &view); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, stdout)
	}
	if !strings.Contains(stderr, "Wrote RDP file to "+rdpPath) {
		t.Errorf("stderr missing the RDP file status:\n%s", stderr)
	}
	if _, err := os.Stat(rdpPath); err != nil {
		t.Errorf("RDP file not written: %v", err)
	}
}

func TestListDebugSeatsShowsRequestedCredentials(t *testing.T) {
	newDebugSeatCommandServer(t, http.StatusOK, `{"seats":[`+readyWindowsSeatJSON+`]}`, nil)

	var err error
	masked := captureStdout(t, func() { err = runListDebugSeats([]string{"--org", "o"}) })
	if err != nil {
		t.Fatalf("runListDebugSeats: %v", err)
	}
	if strings.Contains(masked, "RDP credential") {
		t.Errorf("default list shows credentials:\n%s", masked)
	}

	shown := captureStdout(t, func() { err = runListDebugSeats([]string{"--org", "o", "--show-encrypted"}) })
	if err != nil {
		t.Fatalf("runListDebugSeats --show-encrypted: %v", err)
	}
	if !strings.Contains(shown, "RDP credential: developer / ENCRYPTED") {
		t.Errorf("--show-encrypted list missing the credential:\n%s", shown)
	}
}

func TestListDebugSeatsShowPasswordDecrypts(t *testing.T) {
	_, priv, err := generateRdpKeyPair()
	if err != nil {
		t.Fatalf("generateRdpKeyPair: %v", err)
	}
	encrypted := encryptRdpPasswordForTest(t, &priv.PublicKey, "s3cret")
	seat := strings.Replace(readyWindowsSeatJSON, "ENCRYPTED", encrypted, 1)
	newDebugSeatCommandServer(t, http.StatusOK, `{"seats":[`+seat+`]}`, nil)
	if err := storeRdpPrivateKey("gdn-1", priv); err != nil {
		t.Fatalf("storeRdpPrivateKey: %v", err)
	}

	stdout := captureStdout(t, func() { err = runListDebugSeats([]string{"--org", "o", "--show-password"}) })
	if err != nil {
		t.Fatalf("runListDebugSeats --show-password: %v", err)
	}
	if !strings.Contains(stdout, "RDP credential: developer / s3cret") {
		t.Errorf("--show-password list missing the decrypted password:\n%s", stdout)
	}
}

// encryptRdpPasswordForTest encrypts password to pub the way the debug service
// does: a compact JWE with RSA-OAEP-256 and A256GCM.
func encryptRdpPasswordForTest(t *testing.T, pub *rsa.PublicKey, password string) string {
	t.Helper()
	encrypter, err := josejwe.NewEncrypter(josejwe.A256GCM, josejwe.Recipient{Algorithm: josejwe.RSA_OAEP_256, Key: pub}, nil)
	if err != nil {
		t.Fatalf("NewEncrypter: %v", err)
	}
	obj, err := encrypter.Encrypt([]byte(password))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	compact, err := obj.CompactSerialize()
	if err != nil {
		t.Fatalf("CompactSerialize: %v", err)
	}
	return compact
}

func TestPrintDebugSeatDetailShowsConnection(t *testing.T) {
	view := debugSeatView{SeatID: "gdn-1", Name: "seat-1", Status: "READY", Connection: &debugSeatConnectionView{
		AccessIP: "192.0.2.10", AccessName: "seat.example", RDPPort: 3389, SSHPort: 22, SSHUser: "ubuntu",
		RdpCredentials: []debugSeatRdpCredentialView{{User: "developer", Password: passwordPlaceholder}},
	}}
	out := captureStdout(t, func() { printDebugSeatDetail(view) })
	for _, want := range []string{
		"  Connection:\n",
		"    Access IP:  192.0.2.10\n",
		"    Access:     seat.example\n",
		"    RDP port:   3389\n",
		"    SSH port:   22 (user ubuntu)\n",
		"    RDP credential: developer / " + passwordPlaceholder + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("detail output missing %q:\n%s", want, out)
		}
	}
	none := captureStdout(t, func() { printDebugSeatDetail(debugSeatView{SeatID: "gdn-2", Name: "b"}) })
	if strings.Contains(none, "Connection:") {
		t.Errorf("detail output without a connection prints one:\n%s", none)
	}
}
