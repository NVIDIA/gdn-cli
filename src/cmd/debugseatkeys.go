// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	josejwe "github.com/go-jose/go-jose/v4"
)

// rdpKeyBits matches the web portal's key size (src/lib/debug-seats/rdp-keys.ts).
const rdpKeyBits = 2048

// RDP passwords come back as JWE Compact Serialization, RSA-OAEP-256 wrapping
// a content key that encrypts the payload under A256GCM. This matches the web
// portal exactly (src/lib/debug-seats/rdp-keys.ts) so a CLI-generated key
// pair and DAS's response are interoperable with it.
var (
	rdpJWEKeyAlgorithms    = []josejwe.KeyAlgorithm{josejwe.RSA_OAEP_256}
	rdpJWEContentEncrypion = []josejwe.ContentEncryption{josejwe.A256GCM}
)

// debugSeatPublicJWK is the RSA-OAEP-256 public JWK sent as passwordKey on
// create. It is built by hand rather than through go-jose's
// JSONWebKey.MarshalJSON: DAS's seat-side decoder rejects an "alg" member
// (matching a quirk documented in the web portal's rdp-keys.ts — including it
// has been observed to cause K8s scheduling failures), so the JSON shape has
// to stay exactly {kty, n, e, kid, use}.
type debugSeatPublicJWK struct {
	Kty string `json:"kty"`
	N   string `json:"n"`
	E   string `json:"e"`
	Kid string `json:"kid"`
	Use string `json:"use"`
}

// generateRdpKeyPair creates a fresh RSA keypair for RDP password encryption.
// The returned JWK is what gets sent as passwordKey; the private key is the
// caller's to store (see storeRdpPrivateKey).
func generateRdpKeyPair() (debugSeatPublicJWK, *rsa.PrivateKey, error) {
	priv, err := rsa.GenerateKey(rand.Reader, rdpKeyBits)
	if err != nil {
		return debugSeatPublicJWK{}, nil, fmt.Errorf("generate RDP key pair: %w", err)
	}
	kid, err := randomKeyID()
	if err != nil {
		return debugSeatPublicJWK{}, nil, err
	}
	pub := debugSeatPublicJWK{
		Kty: "RSA",
		N:   base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes()),
		E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.PublicKey.E)).Bytes()),
		Kid: kid,
		Use: "enc",
	}
	return pub, priv, nil
}

// randomKeyID returns an RFC 4122 v4 UUID string, matching the format of the
// web portal's crypto.randomUUID() kid.
func randomKeyID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate key id: %w", err)
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16]), nil
}

// debugSeatKeysDir is where generated RDP private keys are stored, following
// the same directory convention as the org config file: ~/.config/gdn by
// default, honoring XDG_CONFIG_HOME / GDN_CONFIG_FILE.
func debugSeatKeysDir() string {
	cfgPath := defaultConfigPath()
	if cfgPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(cfgPath), "debug-seat-keys")
}

// debugSeatKeyPath is the key file for a seat id. The id comes from the API,
// so one that is not a plain file name is rejected rather than allowed to
// point outside the keys directory.
func debugSeatKeyPath(seatID string) (string, error) {
	if seatID == "" || seatID == "." || seatID == ".." || strings.ContainsAny(seatID, `/\`) {
		return "", fmt.Errorf("invalid seat id %q for an RDP private key file name", seatID)
	}
	dir := debugSeatKeysDir()
	if dir == "" {
		return "", fmt.Errorf("could not determine a config directory to store the RDP private key (no home directory)")
	}
	return filepath.Join(dir, seatID+".pem"), nil
}

// storeRdpPrivateKey persists priv for seatID so a later "debug-seat get
// --show-password" can find it without the caller passing --private-key-file.
func storeRdpPrivateKey(seatID string, priv *rsa.PrivateKey) error {
	path, err := debugSeatKeyPath(seatID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create RDP key directory: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return fmt.Errorf("marshal RDP private key: %w", err)
	}
	block := &pem.Block{Type: "PRIVATE KEY", Bytes: der}
	if err := writePrivateFile(path, pem.EncodeToMemory(block)); err != nil {
		return fmt.Errorf("write RDP private key: %w", err)
	}
	return nil
}

// writePrivateFile writes data to path readable only by the owner. It writes a
// new 0600 file in the same directory and renames it over path, so a file
// already at path with a looser mode never holds the data.
func writePrivateFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// loadRdpPrivateKey returns the locally stored private key for seatID. A
// missing file is not an error: callers treat (nil, nil) as "no local key
// found" rather than a hard failure, since a seat's key may have been
// generated on another machine or supplied via --jwk-file at create.
func loadRdpPrivateKey(seatID string) (*rsa.PrivateKey, error) {
	path, err := debugSeatKeyPath(seatID)
	if err != nil {
		return nil, err
	}
	return readRSAPrivateKeyPEM(path, true)
}

// loadRdpPrivateKeyFile reads an explicit --private-key-file path. Unlike
// loadRdpPrivateKey, a missing file here is always an error: the caller named
// this file directly.
func loadRdpPrivateKeyFile(path string) (*rsa.PrivateKey, error) {
	return readRSAPrivateKeyPEM(path, false)
}

func readRSAPrivateKeyPEM(path string, missingOK bool) (*rsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if missingOK && os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read RDP private key %q: %w", path, err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("invalid RDP private key file %q: not PEM-encoded", path)
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse RDP private key %q: %w", path, err)
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("RDP private key file %q is not an RSA key", path)
	}
	return rsaKey, nil
}

// decryptRdpPassword decrypts a JWE Compact Serialization RDP password
// (connection.rdpCredentials[].password) with priv.
func decryptRdpPassword(priv *rsa.PrivateKey, encrypted string) (string, error) {
	obj, err := josejwe.ParseEncrypted(encrypted, rdpJWEKeyAlgorithms, rdpJWEContentEncrypion)
	if err != nil {
		return "", fmt.Errorf("parse encrypted RDP password: %w", err)
	}
	plain, err := obj.Decrypt(priv)
	if err != nil {
		return "", fmt.Errorf("decrypt RDP password: %w", err)
	}
	return string(plain), nil
}

// rdpJWKPrivateMembers are RSA private-key JWK members (RFC 7518 §6.3.2).
// Their presence in a user-supplied "public" JWK means the file is actually a
// private key, which readJWKFile must refuse to forward as passwordKey.
var rdpJWKPrivateMembers = []string{"d", "p", "q", "dp", "dq", "qi", "oth"}

// readJWKFile reads a user-supplied public JWK file (--jwk-file) and returns
// its raw JSON, verbatim, as the passwordKey value. It rejects files that
// carry RSA private-key material or an "alg" member (DAS's seat-side decoder
// rejects "alg" — see debugSeatPublicJWK), so the CLI never forwards a
// private key or a shape DAS will reject.
func readJWKFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read JWK file %q: %w", path, err)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return "", fmt.Errorf("JWK file %q is not valid JSON: %w", path, err)
	}
	for _, member := range []string{"kty", "n", "e"} {
		if _, ok := probe[member]; !ok {
			return "", fmt.Errorf("JWK file %q does not look like an RSA public JWK (missing %q)", path, member)
		}
	}
	for _, member := range rdpJWKPrivateMembers {
		if _, ok := probe[member]; ok {
			return "", fmt.Errorf("JWK file %q contains RSA private key material (%q); pass only the public key", path, member)
		}
	}
	if _, ok := probe["alg"]; ok {
		return "", fmt.Errorf("JWK file %q must not include an %q member (rejected by the seat-side decoder)", path, "alg")
	}
	return string(raw), nil
}
