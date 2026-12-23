// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// debugSeatClient is the GDN debug-seat API
// (/v1/orgs/{org}/gdn-debug/debug-seats). Like portalClient it is served by
// the NGC gateway (KAS) and uses the same NGC API key, so it defaults to the
// NGC base URL.
type debugSeatClient struct {
	baseURL string
	apiKey  string
	org     string
	http    *http.Client
}

func newDebugSeat(baseURL, apiKey, org string, hc *http.Client) *debugSeatClient {
	return &debugSeatClient{strings.TrimRight(firstNonEmpty(baseURL, ngcDefaultBaseURL), "/"), apiKey, org, hc}
}

// debugSeatAppVersion identifies the GDN app version a seat streams.
type debugSeatAppVersion struct {
	AppID   string `json:"appId"`
	Version string `json:"version"`
}

// debugSeatLaunchConfig is a free-form bag of FE-owned launch metadata; the
// backend does not constrain its shape, so it passes through untouched.
type debugSeatLaunchConfig map[string]any

type debugSeatRdpCredential struct {
	User string `json:"user"`
	// Password is JWE Compact Serialization (RSA-OAEP-256 + A256GCM),
	// encrypted to the passwordKey supplied on create. See debugseatkeys.go.
	Password string `json:"password"`
}

type debugSeatConnection struct {
	AccessIP       string                   `json:"accessIp,omitempty"`
	SSHPort        int                      `json:"sshPort,omitempty"`
	SSHUser        string                   `json:"sshUser,omitempty"`
	RDPPort        int                      `json:"rdpPort,omitempty"`
	AccessName     string                   `json:"accessName,omitempty"`
	RdpCredentials []debugSeatRdpCredential `json:"rdpCredentials,omitempty"`
}

type debugSeatSetupError struct {
	ErrorCode int    `json:"errorCode"`
	Message   string `json:"message"`
}

// debugSeat is a seat as the API returns it. ID is the seat id every
// seat-scoped call is addressed by and the value the session APIs take as
// streamLookupId. Zone is read only to name .rdp files the way the web
// portal does.
type debugSeat struct {
	ID           string                `json:"id"`
	Name         string                `json:"name"`
	AppVersion   debugSeatAppVersion   `json:"appVersion"`
	InstanceType string                `json:"instanceType,omitempty"`
	OsType       string                `json:"osType,omitempty"`
	Prewarmed    bool                  `json:"prewarmed,omitempty"`
	Status       string                `json:"status"`
	CoverageArea string                `json:"coverageArea,omitempty"`
	Zone         string                `json:"zone,omitempty"`
	RdpHost      string                `json:"rdpHost,omitempty"`
	SSHHost      string                `json:"sshHost,omitempty"`
	CreatedAt    string                `json:"createdAt,omitempty"`
	ExpiresAt    string                `json:"expiresAt,omitempty"`
	LaunchConfig debugSeatLaunchConfig `json:"launchConfig,omitempty"`
	SetupError   *debugSeatSetupError  `json:"setupError,omitempty"`
	Connection   *debugSeatConnection  `json:"connection,omitempty"`
}

type createDebugSeatReq struct {
	Name string `json:"name"`
	// CoverageArea is where the seat is created; the service selects the
	// zone within it.
	CoverageArea string              `json:"coverageArea"`
	InstanceType string              `json:"instanceType"`
	AppVersion   debugSeatAppVersion `json:"appVersion"`
	// OsType is Windows or Linux; the service creates Windows when omitted.
	OsType       string                 `json:"osType,omitempty"`
	SSHEnabled   bool                   `json:"sshEnabled"`
	SSHKey       string                 `json:"sshKey,omitempty"`
	LaunchConfig *debugSeatLaunchConfig `json:"launchConfig,omitempty"`
	// PasswordKey is a string-encoded RSA-OAEP-256 public JWK used by DAS to
	// encrypt the seat's RDP password. See debugseatkeys.go.
	PasswordKey     string `json:"passwordKey"`
	VmLifetime      int    `json:"vmLifetime,omitempty"`
	SecurityProfile string `json:"securityProfile,omitempty"`
	// RequirePrewarm fails the create rather than falling back when no zone
	// in the coverage area has a pre-warmed pool for the app.
	RequirePrewarm bool `json:"requirePrewarm,omitempty"`
}

type createDebugSeatResp struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Prewarmed bool   `json:"prewarmed"`
}

type updateDebugSeatReq struct {
	// ExtendBy is in seconds on the wire (converted to hours server-side).
	ExtendBy      *int64                 `json:"extendBy,omitempty"`
	LaunchConfig  *debugSeatLaunchConfig `json:"launchConfig,omitempty"`
	AllowClientIP *bool                  `json:"allowClientIp,omitempty"`
}

type updateDebugSeatResp struct {
	ID        string `json:"id"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	// UserIP is the public IPv4 allowlisted for RDP when allowClientIp was set.
	UserIP string `json:"userIp,omitempty"`
}

type debugSeatCoverageArea struct {
	ID      string   `json:"id"`
	OsTypes []string `json:"osTypes"`
	// PrewarmAvailable is set only when the request named an app.
	PrewarmAvailable *bool `json:"prewarmAvailable,omitempty"`
}

type debugSeatInstanceTypeOption struct {
	ID      string   `json:"id"`
	Enabled bool     `json:"enabled"`
	OsTypes []string `json:"osTypes"`
}

type debugSeatCoverageAreaConfig struct {
	InstanceTypes []debugSeatInstanceTypeOption `json:"instanceTypes"`
	Enabled       bool                          `json:"enabled"`
	OsTypes       []string                      `json:"osTypes"`
}

// debugSeatOrgCapacity is the org's debug-seat quota. The capacity response
// also breaks capacity down per zone; that part is not decoded.
type debugSeatOrgCapacity struct {
	Capacity  int `json:"capacity"`
	Available int `json:"available"`
}

func (c *debugSeatClient) listDebugSeats(ctx context.Context) ([]debugSeat, error) {
	var out struct {
		Seats []debugSeat `json:"seats"`
	}
	if err := c.get(ctx, c.seatsURL(""), &out); err != nil {
		return nil, fmt.Errorf("list debug seats: %w", err)
	}
	return out.Seats, nil
}

func (c *debugSeatClient) getDebugSeat(ctx context.Context, seatID string) (*debugSeat, error) {
	var out debugSeat
	if err := c.get(ctx, c.seatURL(seatID), &out); err != nil {
		return nil, fmt.Errorf("get debug seat: %w", err)
	}
	return &out, nil
}

func (c *debugSeatClient) createDebugSeat(ctx context.Context, req createDebugSeatReq) (*createDebugSeatResp, error) {
	var out createDebugSeatResp
	if err := c.post(ctx, c.seatsURL(""), req, &out); err != nil {
		return nil, fmt.Errorf("create debug seat: %w", err)
	}
	return &out, nil
}

func (c *debugSeatClient) updateDebugSeat(ctx context.Context, seatID string, req updateDebugSeatReq) (*updateDebugSeatResp, error) {
	var out updateDebugSeatResp
	if err := c.patch(ctx, c.seatURL(seatID), req, &out); err != nil {
		return nil, fmt.Errorf("update debug seat: %w", err)
	}
	return &out, nil
}

func (c *debugSeatClient) deleteDebugSeat(ctx context.Context, seatID string) error {
	if err := c.delete(ctx, c.seatURL(seatID)); err != nil {
		return fmt.Errorf("delete debug seat: %w", err)
	}
	return nil
}

// listCoverageAreas lists where the org can create a seat. With appID, each
// area also reports whether it has a pre-warmed pool for that app.
func (c *debugSeatClient) listCoverageAreas(ctx context.Context, appID string) ([]debugSeatCoverageArea, error) {
	var out struct {
		CoverageAreas []debugSeatCoverageArea `json:"coverageAreas"`
	}
	u := c.seatsURL("coverage-areas")
	if appID != "" {
		u += "?" + url.Values{"appId": {appID}}.Encode()
	}
	if err := c.get(ctx, u, &out); err != nil {
		return nil, fmt.Errorf("list debug seat coverage areas: %w", err)
	}
	return out.CoverageAreas, nil
}

func (c *debugSeatClient) getCoverageAreaConfig(ctx context.Context, coverageArea string) (*debugSeatCoverageAreaConfig, error) {
	var out debugSeatCoverageAreaConfig
	if err := c.get(ctx, c.seatsURL("coverage-areas/"+url.PathEscape(coverageArea)+"/config"), &out); err != nil {
		return nil, fmt.Errorf("get debug seat config: %w", err)
	}
	return &out, nil
}

// getOrgCapacity returns the org's quota, or nil when the response has none.
func (c *debugSeatClient) getOrgCapacity(ctx context.Context) (*debugSeatOrgCapacity, error) {
	var out struct {
		Org *debugSeatOrgCapacity `json:"org"`
	}
	if err := c.get(ctx, c.seatsURL("capacity"), &out); err != nil {
		return nil, fmt.Errorf("get debug seat capacity: %w", err)
	}
	return out.Org, nil
}

func (c *debugSeatClient) seatsURL(suffix string) string {
	u := fmt.Sprintf("%s/v1/orgs/%s/gdn-debug/debug-seats", c.baseURL, c.org)
	if suffix != "" {
		u += "/" + suffix
	}
	return u
}

// seatURL is the URL of one seat, addressed by its seat id.
// The id is escaped as a single path segment.
func (c *debugSeatClient) seatURL(seatID string) string {
	return c.seatsURL(url.PathEscape(seatID))
}

func (c *debugSeatClient) get(ctx context.Context, url string, out any) error {
	return httpJSON(ctx, c.http, c.apiKey, http.MethodGet, url, nil, out)
}

// post and patch create and extend seats. The debug service takes no
// idempotency key for either, so they are never replayed after the server may
// have acted (see retryPolicy.noReplay).
func (c *debugSeatClient) post(ctx context.Context, url string, in, out any) error {
	return c.sendOnce(ctx, http.MethodPost, url, in, out)
}

func (c *debugSeatClient) patch(ctx context.Context, url string, in, out any) error {
	return c.sendOnce(ctx, http.MethodPatch, url, in, out)
}

func (c *debugSeatClient) sendOnce(ctx context.Context, method, url string, in, out any) error {
	r := jsonRequest{hc: c.http, apiKey: c.apiKey, method: method, url: url, in: in, out: out}
	return httpJSONRetry(ctx, r, retryPolicy{noReplay: true})
}

func (c *debugSeatClient) delete(ctx context.Context, url string) error {
	return httpJSON(ctx, c.http, c.apiKey, http.MethodDelete, url, nil, nil)
}
