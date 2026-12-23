// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"encoding/base64"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	josejwe "github.com/go-jose/go-jose/v4"
)

func TestGenerateRdpKeyPairShape(t *testing.T) {
	pub, priv, err := generateRdpKeyPair()
	if err != nil {
		t.Fatalf("generateRdpKeyPair: %v", err)
	}
	if pub.Kty != "RSA" || pub.Use != "enc" || pub.Kid == "" || pub.N == "" || pub.E == "" {
		t.Fatalf("public JWK = %+v", pub)
	}
	if priv.PublicKey.N.Cmp(new(big.Int).SetBytes(mustB64(t, pub.N))) != 0 {
		t.Error("public JWK modulus does not match generated key")
	}

	// The wire format must be exactly {kty, n, e, kid, use} -- no "alg",
	// which DAS's seat-side decoder rejects.
	raw, err := json.Marshal(pub)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := fields["alg"]; ok {
		t.Error("public JWK must not include \"alg\"")
	}
	for _, want := range []string{"kty", "n", "e", "kid", "use"} {
		if _, ok := fields[want]; !ok {
			t.Errorf("public JWK missing %q", want)
		}
	}
}

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("decode base64url: %v", err)
	}
	return b
}

// TestDecryptRdpPasswordRoundTrip encrypts a password the same way DAS does
// (RSA-OAEP-256 wrapping an A256GCM content key, JWE Compact Serialization)
// and checks decryptRdpPassword recovers it -- the same algorithm pair the
// web portal's rdp-keys.ts hard-codes.
func TestDecryptRdpPasswordRoundTrip(t *testing.T) {
	_, priv, err := generateRdpKeyPair()
	if err != nil {
		t.Fatalf("generateRdpKeyPair: %v", err)
	}

	encrypter, err := josejwe.NewEncrypter(josejwe.A256GCM, josejwe.Recipient{
		Algorithm: josejwe.RSA_OAEP_256,
		Key:       &priv.PublicKey,
	}, nil)
	if err != nil {
		t.Fatalf("NewEncrypter: %v", err)
	}
	obj, err := encrypter.Encrypt([]byte("hunter2"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	compact, err := obj.CompactSerialize()
	if err != nil {
		t.Fatalf("CompactSerialize: %v", err)
	}

	got, err := decryptRdpPassword(priv, compact)
	if err != nil {
		t.Fatalf("decryptRdpPassword: %v", err)
	}
	if got != "hunter2" {
		t.Errorf("got %q, want hunter2", got)
	}
}

func TestDecryptRdpPasswordRejectsGarbage(t *testing.T) {
	_, priv, err := generateRdpKeyPair()
	if err != nil {
		t.Fatalf("generateRdpKeyPair: %v", err)
	}
	if _, err := decryptRdpPassword(priv, "not-a-jwe"); err == nil {
		t.Error("expected error for malformed input")
	}
}

func TestStoreAndLoadRdpPrivateKeyRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GDN_CONFIG_FILE", filepath.Join(dir, "config.toml"))

	_, priv, err := generateRdpKeyPair()
	if err != nil {
		t.Fatalf("generateRdpKeyPair: %v", err)
	}
	if err := storeRdpPrivateKey("gdn-1", priv); err != nil {
		t.Fatalf("storeRdpPrivateKey: %v", err)
	}

	path, err := debugSeatKeyPath("gdn-1")
	if err != nil {
		t.Fatalf("debugSeatKeyPath: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("key file perms = %v, want 0600", info.Mode().Perm())
	}
	if !strings.Contains(path, "debug-seat-keys") {
		t.Errorf("key path %q not under debug-seat-keys/", path)
	}

	loaded, err := loadRdpPrivateKey("gdn-1")
	if err != nil {
		t.Fatalf("loadRdpPrivateKey: %v", err)
	}
	if loaded == nil || loaded.PublicKey.N.Cmp(priv.PublicKey.N) != 0 {
		t.Error("loaded key does not match stored key")
	}

	// No key stored for a different seat id: (nil, nil), not an error.
	missing, err := loadRdpPrivateKey("gdn-2")
	if err != nil || missing != nil {
		t.Errorf("loadRdpPrivateKey(missing) = %v, %v, want nil, nil", missing, err)
	}
}

func TestLoadRdpPrivateKeyFileMissingIsError(t *testing.T) {
	if _, err := loadRdpPrivateKeyFile("/nonexistent/path/key.pem"); err == nil {
		t.Error("expected error for missing --private-key-file")
	}
}

func TestReadJWKFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pub.jwk.json")
	if err := os.WriteFile(path, []byte(`{"kty":"RSA","n":"abc","e":"AQAB"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readJWKFile(path)
	if err != nil {
		t.Fatalf("readJWKFile: %v", err)
	}
	if !strings.Contains(got, `"n":"abc"`) {
		t.Errorf("got %q", got)
	}

	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"kty":"RSA"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readJWKFile(badPath); err == nil {
		t.Error("expected error for JWK missing \"n\"")
	}
}

func TestDebugSeatKeyPathRejectsNonFileNameIDs(t *testing.T) {
	t.Setenv("GDN_CONFIG_FILE", filepath.Join(t.TempDir(), "config.toml"))
	for _, id := range []string{"", ".", "..", "../x", "a/b", `a\b`} {
		if _, err := debugSeatKeyPath(id); err == nil {
			t.Errorf("debugSeatKeyPath(%q) = nil error, want rejection", id)
		}
	}
	if _, err := debugSeatKeyPath("73a9dd47-e959-472b-b2f1-a5973299b83a"); err != nil {
		t.Errorf("debugSeatKeyPath(uuid) = %v", err)
	}
}

func TestStoreRdpPrivateKeyTightensAnExistingFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	t.Setenv("GDN_CONFIG_FILE", filepath.Join(t.TempDir(), "config.toml"))
	path, err := debugSeatKeyPath("gdn-1")
	if err != nil {
		t.Fatalf("debugSeatKeyPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}

	_, priv, err := generateRdpKeyPair()
	if err != nil {
		t.Fatalf("generateRdpKeyPair: %v", err)
	}
	if err := storeRdpPrivateKey("gdn-1", priv); err != nil {
		t.Fatalf("storeRdpPrivateKey: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("key file perms = %v, want 0600", info.Mode().Perm())
	}
	if loaded, err := loadRdpPrivateKey("gdn-1"); err != nil || loaded == nil {
		t.Errorf("loadRdpPrivateKey = %v, %v", loaded, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("key directory holds %d entries, want only the key file", len(entries))
	}
}
