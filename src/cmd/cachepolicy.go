// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"
)

const (
	flagCachePolicy   = "cache-policy"
	flagPreCacheUntil = "pre-cache-until"

	cacheModePreCache = "PRE_CACHE"
	cacheModeOnDemand = "ON_DEMAND"

	// cachePolicyDefault is the --cache-policy value of "app version update"
	// that removes the stored policy, so that GDN's default, ON_DEMAND, applies.
	cachePolicyDefault = "default"

	problemInsufficientEntitlement = "urn:kaizen:problem-details:insufficient-entitlement"
	problemConcurrentUpdate        = "urn:kaizen:problem-details:concurrent-update"
)

// cacheModes are the modes the CLI writes. GDN can return other modes, which
// the CLI shows as they are.
var cacheModes = []string{cacheModePreCache, cacheModeOnDemand}

const (
	usageCachePolicy   = "cache policy of the version: PRE_CACHE | ON_DEMAND (GDN's default, ON_DEMAND, applies when omitted)"
	usagePreCacheUntil = "RFC 3339 time after which GDN stops pre-caching the version, e.g. 2026-12-31T00:00:00Z (only with --cache-policy PRE_CACHE)"
)

// cachePolicy is the GDN CachePolicy of an application version: PRE_CACHE
// builds caches in every metro region of the application's coverage areas
// before any session starts, and ON_DEMAND builds them on the first session.
// EndsAt is only valid with PRE_CACHE.
type cachePolicy struct {
	Mode   string `json:"mode"`
	EndsAt string `json:"endsAt,omitempty"`
}

// String renders the policy for people, for example "PRE_CACHE until 2026-12-31T00:00:00Z".
func (p *cachePolicy) String() string {
	if p == nil {
		return cacheModeOnDemand
	}
	if p.EndsAt != "" {
		return p.Mode + " until " + p.EndsAt
	}
	return p.Mode
}

// storedCachePolicy returns the policy a version stores. A version with no
// stored policy has GDN's default, ON_DEMAND.
func storedCachePolicy(v *gdnVersion) cachePolicy {
	if v == nil || v.CachePolicy == nil {
		return cachePolicy{Mode: cacheModeOnDemand}
	}
	return *v.CachePolicy
}

// parseCachePolicyFlags turns --cache-policy and --pre-cache-until into the
// policy to send. A nil policy with a nil error means "send none": on create
// that leaves the field out, and on update it is the "default" reset, which
// the caller tells apart through allowDefault. EndsAt is sent in UTC.
func parseCachePolicyFlags(mode, until string, allowDefault bool) (*cachePolicy, error) {
	mode = strings.TrimSpace(mode)
	until = strings.TrimSpace(until)
	if mode == "" {
		if until != "" {
			return nil, fmt.Errorf("--%s needs --%s %s", flagPreCacheUntil, flagCachePolicy, cacheModePreCache)
		}
		return nil, nil
	}
	if allowDefault && strings.EqualFold(mode, cachePolicyDefault) {
		if until != "" {
			return nil, fmt.Errorf("--%s needs --%s %s", flagPreCacheUntil, flagCachePolicy, cacheModePreCache)
		}
		return nil, nil
	}
	allowed := cacheModes
	if allowDefault {
		allowed = append(append([]string{}, cacheModes...), cachePolicyDefault)
	}
	mode = strings.ToUpper(mode)
	if err := (enumCheck{"--" + flagCachePolicy, mode, allowed}).err(); err != nil {
		return nil, err
	}
	p := &cachePolicy{Mode: mode}
	if until == "" {
		return p, nil
	}
	if mode != cacheModePreCache {
		return nil, fmt.Errorf("--%s needs --%s %s, got %s", flagPreCacheUntil, flagCachePolicy, cacheModePreCache, mode)
	}
	t, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return nil, fmt.Errorf("--%s must be an RFC 3339 time such as 2026-12-31T00:00:00Z, got %q", flagPreCacheUntil, until)
	}
	p.EndsAt = t.UTC().Format(time.RFC3339)
	return p, nil
}

// updateVersionReq is the PATCH body of Update Application Version.
// CachePolicy has no omitempty: nil is sent as null, which removes the stored
// policy, and an object replaces the whole stored policy.
type updateVersionReq struct {
	CachePolicy *cachePolicy `json:"cachePolicy"`
}

// updateVersion PATCHes one version. GDN answers 503 concurrent-update with
// Retry-After when another write to the application won the race; nothing is
// written then, so the request is sent again after the delay. log reports
// each retry.
func (c *portalClient) updateVersion(ctx context.Context, appID, versionID string, req updateVersionReq, log retryLogger) (*gdnVersion, error) {
	var out gdnVersion
	r := jsonRequest{hc: c.http, apiKey: c.apiKey, method: http.MethodPatch, url: c.appsURL(appID + "/versions/" + versionID), in: req, out: &out}
	if err := httpJSONRetry(ctx, r, retryPolicy{log: log}); err != nil {
		return nil, cachePolicyWriteError(appID, versionID, err)
	}
	return &out, nil
}

// cachePolicyWriteError explains the refusals of a cache policy write.
func cachePolicyWriteError(appID, versionID string, err error) error {
	var se *httpStatusError
	if !errors.As(err, &se) {
		return fmt.Errorf("update application version: %w", err)
	}
	p := se.problem()
	switch {
	case se.Code == http.StatusForbidden && p.Type == problemInsufficientEntitlement:
		return &userMessageError{err: err, msg: fmt.Sprintf(
			"the cache policy of version %s (app %s) was not changed: pre-caching is not available to this account.\n"+
				"A request that shortens or ends pre-caching is always accepted.", versionID, appID) + gdnDetail(p)}
	case se.Code == http.StatusServiceUnavailable && p.Type == problemConcurrentUpdate:
		return &userMessageError{err: err, msg: fmt.Sprintf(
			"the cache policy of version %s (app %s) was not changed: other changes to the application were saved while this update ran, on every attempt.\n"+
				"Nothing was written. Run the command again.", versionID, appID) + gdnDetail(p)}
	case se.Code == http.StatusBadRequest:
		return &userMessageError{err: err, msg: fmt.Sprintf(
			"GDN refused the cache policy of version %s (app %s).", versionID, appID) + gdnDetail(p)}
	case se.Code == http.StatusNotFound:
		return &userMessageError{err: err, msg: fmt.Sprintf(
			"version %s of app %s was not found.\nRun \"gdn app version list --app-id %s\" to see valid version ids.", versionID, appID, appID) + gdnDetail(p)}
	}
	return fmt.Errorf("update application version: %w", err)
}

// cachePolicyIgnoredWarning is the warning for a write that sent a cache
// policy and got a version back without one: GDN environments that do not
// offer cache policies ignore the field on writes and leave it out of reads.
func cachePolicyIgnoredWarning(versionID string) cliWarning {
	return cliWarning{
		Message:    fmt.Sprintf("GDN did not store the cache policy of version %s", versionID),
		Suggestion: "this GDN environment does not offer cache policies, so the version keeps GDN's default, ON_DEMAND",
	}
}

// --- cache status types -----------------------------------------------------

// The cache status enums are strings: GDN can add values, and the CLI prints
// a value it does not know as it is.

// versionCacheStatus is the GDN ApplicationVersionCacheStatus.
type versionCacheStatus struct {
	CachePolicy   cachePolicy                  `json:"cachePolicy"`
	State         string                       `json:"state"`
	Reason        string                       `json:"reason,omitempty"`
	Readiness     string                       `json:"readiness"`
	CoverageAreas []coverageAreaCacheStatus    `json:"coverageAreas"`
	Artifacts     []versionArtifactCacheStatus `json:"artifacts"`
}

type coverageAreaCacheStatus struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	Readiness string `json:"readiness"`
}

type versionArtifactCacheStatus struct {
	Artifact                 cacheArtifact             `json:"artifact"`
	State                    string                    `json:"state"`
	Reason                   string                    `json:"reason,omitempty"`
	Readiness                string                    `json:"readiness"`
	CoverageAreas            []coverageAreaCacheStatus `json:"coverageAreas"`
	PreCachedByOtherVersions *bool                     `json:"preCachedByOtherVersions,omitempty"`
}

// cacheArtifact is the NGC artifact that a cache status is about.
type cacheArtifact struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	OrgName   string `json:"orgName"`
	TeamName  string `json:"teamName,omitempty"`
	Name      string `json:"name"`
	VersionID string `json:"versionId"`
	Size      int64  `json:"size"`
}

func (a cacheArtifact) ngcURI() string {
	return artifactRef{OrgName: a.OrgName, TeamName: a.TeamName, Name: a.Name, VersionID: a.VersionID}.ngcURI()
}

// getVersionCacheStatus reads the cache status of a version. It returns the
// response body as GDN sent it, for --json, next to the decoded status.
func (c *portalClient) getVersionCacheStatus(ctx context.Context, appID, versionID string) (*versionCacheStatus, json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.get(ctx, c.appsURL(appID+"/versions/"+versionID+"/cache-status"), &raw); err != nil {
		return nil, nil, cacheStatusReadError(appID, versionID, err)
	}
	var status versionCacheStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		return nil, nil, fmt.Errorf("decode cache status: %w", err)
	}
	return &status, raw, nil
}

// cacheStatusReadError explains a 404: GDN environments that do not offer
// cache policies answer 404 for every version.
func cacheStatusReadError(appID, versionID string, err error) error {
	var se *httpStatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		return &userMessageError{err: err, msg: fmt.Sprintf(
			"GDN has no cache status for version %s of app %s: the version does not exist, or this GDN environment does not offer cache status.\n"+
				"Run \"gdn app version list --app-id %s\" to see valid version ids.", versionID, appID, appID) + gdnDetail(se.problem())}
	}
	return fmt.Errorf("get cache status: %w", err)
}

// --- gdn app version update -------------------------------------------------

func runUpdateVersion(args []string) error {
	const name = "app version update"
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	appID := fs.String(flagAppID, "", "GDN application id (required)")
	versionID := fs.String("version-id", "", "version id to update (required)")
	mode := fs.String(flagCachePolicy, "", "cache policy: PRE_CACHE | ON_DEMAND, or default to remove the stored policy (required)")
	until := fs.String(flagPreCacheUntil, "", usagePreCacheUntil)
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output the updated cache policy as JSON")
	dryRun := fs.Bool(flagDryRun, false, "print what would change, make no API calls")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, name, "Update an application version. The cache policy says what GDN does with the caches of the version: PRE_CACHE builds them in every metro region of the application's coverage areas before any session starts and keeps them fresh, and ON_DEMAND builds them on the first session.",
		[]string{
			"gdn app version update --app-id <id> --version-id <ver> --cache-policy PRE_CACHE",
			"gdn app version update --app-id <id> --version-id <ver> --cache-policy PRE_CACHE --pre-cache-until 2026-12-31T00:00:00Z",
			"gdn app version update --app-id <id> --version-id <ver> --cache-policy default",
		},
		helpSection{"Required", []string{
			"--app-id ID             GDN application id",
			"--version-id ID         version to update",
			"--cache-policy MODE     PRE_CACHE | ON_DEMAND | default",
			helpLineOrg,
		}},
		helpSection{"Common", []string{
			"--pre-cache-until TIME  RFC 3339 end of pre-caching (PRE_CACHE only)",
			"--dry-run               print what would change",
			"--json                  output the result as JSON",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if *appID == "" {
		return failMissingAppID(fs)
	}
	if *versionID == "" {
		return failMissingVersionID(fs, *appID)
	}
	if strings.TrimSpace(*mode) == "" {
		return failUsageWithFix(fs, "--cache-policy is required", func() {
			printCommandHints(os.Stderr, "Fix",
				commandHint{Text: "Pre-cache the version", Command: fmt.Sprintf("gdn app version update --app-id %s --version-id %s --cache-policy PRE_CACHE", *appID, *versionID)},
			)
		})
	}
	policy, err := parseCachePolicyFlags(*mode, *until, true)
	if err != nil {
		return failUsage(fs, "%v", err)
	}
	if err := requireNGCCreds(*dryRun, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() {
			printCredentialFix(os.Stderr)
		})
	}

	if *dryRun {
		fmt.Printf("[dry-run] would set the cache policy of version %s (app %s) to %s\n", *versionID, *appID, describeRequestedPolicy(policy))
		return nil
	}

	ctx, stop := signalCtx()
	defer stop()
	portal := newPortal(envOr("NGC_BASE_URL", ""), *apiKey, *org, secureClient)
	ver, err := portal.updateVersion(ctx, *appID, *versionID, updateVersionReq{CachePolicy: policy}, logStderr)
	if err != nil {
		return err
	}
	if policy != nil && ver.CachePolicy == nil {
		emitWarning(cachePolicyIgnoredWarning(*versionID))
	}
	stored := storedCachePolicy(ver)
	if *asJSON {
		return printJSON(map[string]any{"app_id": *appID, "version_id": *versionID, "cache_policy": stored})
	}
	fmt.Printf("Set the cache policy of version %s (app %s) to %s\n", *versionID, *appID, stored.String())
	if stored.Mode == cacheModePreCache {
		fmt.Printf("Follow the progress with \"gdn app version cache-status --app-id %s --version-id %s\"\n", *appID, *versionID)
	}
	return nil
}

// describeRequestedPolicy renders the policy that a write sends; nil is the
// "default" reset.
func describeRequestedPolicy(p *cachePolicy) string {
	if p == nil {
		return "GDN's default (" + cacheModeOnDemand + ")"
	}
	return p.String()
}

func failMissingVersionID(fs *flag.FlagSet, appID string) error {
	return failUsageWithFix(fs, "--version-id is required", func() {
		printCommandHints(os.Stderr, "Fix",
			commandHint{Text: "List versions to find a version id", Command: fmt.Sprintf("gdn app version list --app-id %s", appID)},
		)
	})
}

// --- gdn app version cache-status -------------------------------------------

func runVersionCacheStatus(args []string) error {
	const name = "app version cache-status"
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	appID := fs.String(flagAppID, "", "GDN application id (required)")
	versionID := fs.String("version-id", "", "version id (required)")
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "print GDN's cache status response as JSON")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, name, "Show the cache status of an application version: the cache policy that applies, and the cache state and readiness by coverage area and by artifact.",
		[]string{
			"gdn app version cache-status --app-id <id> --version-id <ver>",
			"gdn app version cache-status --app-id <id> --version-id <ver> --json",
		},
		helpSection{"Required", []string{
			"--app-id ID             GDN application id",
			"--version-id ID         version to read",
			helpLineOrg,
		}},
		helpSection{"Common", []string{
			"--json                  output GDN's response as JSON",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if *appID == "" {
		return failMissingAppID(fs)
	}
	if *versionID == "" {
		return failMissingVersionID(fs, *appID)
	}
	if err := requireNGCCreds(false, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() {
			printCredentialFix(os.Stderr)
		})
	}

	ctx, stop := signalCtx()
	defer stop()
	status, raw, err := newPortal(envOr("NGC_BASE_URL", ""), *apiKey, *org, secureClient).getVersionCacheStatus(ctx, *appID, *versionID)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(raw)
	}
	printVersionCacheStatus(*appID, *versionID, status)
	return nil
}

func printVersionCacheStatus(appID, versionID string, s *versionCacheStatus) {
	fmt.Printf("Cache status of version %s (app %s)\n", versionID, appID)
	fmt.Printf("  policy:    %s\n", s.CachePolicy.String())
	fmt.Printf("  state:     %s\n", stateWithReason(s.State, s.Reason))
	fmt.Printf("  readiness: %s\n", s.Readiness)

	fmt.Println("\nCoverage areas:")
	if len(s.CoverageAreas) == 0 {
		fmt.Println("  none")
	} else {
		printCoverageAreaTable(s.CoverageAreas, "  ")
	}

	fmt.Println("\nArtifacts:")
	if len(s.Artifacts) == 0 {
		fmt.Println("  none")
	}
	for _, a := range s.Artifacts {
		fmt.Printf("  %s (%s, %s)\n", a.Artifact.ngcURI(), a.Artifact.ID, humanBytes(a.Artifact.Size))
		fmt.Printf("    state: %s, readiness: %s\n", stateWithReason(a.State, a.Reason), a.Readiness)
		if a.PreCachedByOtherVersions != nil && *a.PreCachedByOtherVersions {
			fmt.Println("    pre-cached by another version of the account")
		}
		if len(a.CoverageAreas) > 0 {
			printCoverageAreaTable(a.CoverageAreas, "    ")
		}
	}
}

func printCoverageAreaTable(areas []coverageAreaCacheStatus, indent string) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "%sCOVERAGE AREA\tSTATE\tREADINESS\n", indent)
	for _, ca := range areas {
		fmt.Fprintf(w, "%s%s\t%s\t%s\n", indent, ca.Name, stateWithReason(ca.State, ca.Reason), ca.Readiness)
	}
	_ = w.Flush()
}

func stateWithReason(state, reason string) string {
	if reason == "" {
		return state
	}
	return state + " (" + reason + ")"
}
