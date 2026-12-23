// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

const setDefaultVersionCommand = "app version set-default"

func newAppCommand() *cobra.Command {
	app := newGroupCommand("app", "Manage GDN applications")
	app.AddCommand(leafCommand("create", "Upload an app folder and create a GDN application", runCreateApp))
	app.AddCommand(leafCommand("update", "Update a GDN application's instance config", runUpdateApp))
	app.AddCommand(leafCommand("clone", "Clone an existing GDN application", runCloneApp))
	app.AddCommand(leafCommand("delete", "Delete a GDN application and all of its versions", runDeleteApp))
	app.AddCommand(leafCommand("launch", "Obtain a GDN application launch URL", runLaunchApp))
	app.AddCommand(leafCommand("list", "List GDN applications", runListApps))

	setProduction := leafCommand("set-production", "Deprecated alias for "+setDefaultVersionCommand, func(args []string) error {
		return runSetDefaultVersion(args, true)
	})
	setProduction.Aliases = []string{"promote"}
	setProduction.Hidden = true
	setProduction.PreRun = func(cmd *cobra.Command, _ []string) {
		warnDeprecatedCommand("app "+cmd.CalledAs(), setDefaultVersionCommand)
	}
	app.AddCommand(setProduction)

	versionGroup := newGroupCommand("version", "Manage GDN application versions")
	versionGroup.AddCommand(leafCommand("add", "Upload an app folder and add an app version", runAddVersion))
	versionGroup.AddCommand(leafCommand("list", "List an application's versions and mark the default version", runListVersions))
	versionGroup.AddCommand(leafCommand("set-default", "Set the default version for an application", func(args []string) error {
		return runSetDefaultVersion(args, false)
	}))
	versionGroup.AddCommand(leafCommand("update", "Update an application version's cache policy", runUpdateVersion))
	versionGroup.AddCommand(leafCommand("cache-status", "Show the cache status of an application version", runVersionCacheStatus))
	app.AddCommand(versionGroup)
	return app
}

type appListItem struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	DefaultVersionID   string `json:"default_version_id,omitempty"`
	DefaultVersionName string `json:"default_version_name,omitempty"`
	VersionCount       int    `json:"version_count"`
	// ReservationCount and Reserved are omitted when GDN could not read the
	// application's reservations.
	ReservationCount *int                 `json:"reservation_count,omitempty"`
	Reserved         *reservedListEntries `json:"reserved,omitempty"`
}

type reservedListEntries struct {
	InstanceNames []string `json:"instance_names"`
	CoverageAreas []string `json:"coverage_areas"`
}

func runListApps(args []string) error {
	fs := flag.NewFlagSet("app list", flag.ContinueOnError)
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output the application list as JSON")
	namesOnly := fs.Bool("names-only", false, "print only application names, one per line")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "app list", "List GDN applications for the configured org.",
		[]string{
			"gdn app list",
			"gdn app list --names-only",
			"gdn app list --json",
		},
		helpSection{"Required", []string{
			helpLineOrg,
		}},
		helpSection{"Common", []string{
			"--json                  output full JSON",
			"--names-only            print one application name per line",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if err := requireNGCCreds(false, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() {
			printCredentialFix(os.Stderr)
		})
	}

	ctx, stop := signalCtx()
	defer stop()
	apps, err := listApps(ctx, envOr("NGC_BASE_URL", ""), *apiKey, *org)
	if err != nil {
		return err
	}
	return printAppList(apps, *asJSON, *namesOnly)
}

func listApps(ctx context.Context, baseURL, apiKey, org string) ([]gdnApp, error) {
	return newPortal(baseURL, apiKey, org, secureClient).listApps(ctx)
}

type versionListItem struct {
	ID           string      `json:"id"`
	VersionName  string      `json:"version_name,omitempty"`
	Status       string      `json:"status,omitempty"`
	IsDefault    bool        `json:"is_default"`
	IsProduction bool        `json:"is_production"`
	CachePolicy  cachePolicy `json:"cache_policy"`
}

func runListVersions(args []string) error {
	fs := flag.NewFlagSet("app version list", flag.ContinueOnError)
	appID := fs.String(flagAppID, "", "GDN application id (required)")
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output the version list as JSON")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "app version list", "List the versions of a GDN application, marking the default version.",
		[]string{
			"gdn app version list --app-id <id>",
			"gdn app version list --app-id <id> --json",
		},
		helpSection{"Required", []string{
			"--app-id ID             GDN application id",
			helpLineOrg,
		}},
		helpSection{"Common", []string{
			"--json                  output full JSON",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if *appID == "" {
		return failMissingAppID(fs)
	}
	if err := requireNGCCreds(false, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() {
			printCredentialFix(os.Stderr)
		})
	}

	ctx, stop := signalCtx()
	defer stop()
	versions, defaultID, err := newPortal(envOr("NGC_BASE_URL", ""), *apiKey, *org, secureClient).listVersions(ctx, *appID)
	if err != nil {
		return err
	}
	return printVersionList(*appID, versions, defaultID, *asJSON)
}

func printVersionList(appID string, versions []gdnVersion, defaultID string, asJSON bool) error {
	if asJSON {
		items := make([]versionListItem, len(versions))
		for i, v := range versions {
			isDefault := v.ID == defaultID && defaultID != ""
			items[i] = versionListItem{
				ID:           v.ID,
				VersionName:  v.VersionName,
				Status:       v.Status,
				IsDefault:    isDefault,
				IsProduction: isDefault,
				CachePolicy:  storedCachePolicy(&v),
			}
		}
		return printJSON(items)
	}
	fmt.Printf("%d version(s) for app %s:\n", len(versions), appID)
	for _, v := range versions {
		marker := "  "
		if v.ID == defaultID && defaultID != "" {
			marker = "* "
		}
		label := v.ID
		if v.VersionName != "" {
			label = fmt.Sprintf("%s (%s)", v.VersionName, v.ID)
		}
		if v.Status != "" {
			label = fmt.Sprintf("%s [%s]", label, v.Status)
		}
		label = fmt.Sprintf("%s cache: %s", label, v.CachePolicy.String())
		fmt.Printf("%s%s\n", marker, label)
	}
	fmt.Println("\n* = default version")
	return nil
}

func runSetDefaultVersion(args []string, legacy bool) error {
	name := setDefaultVersionCommand
	successLabel, dryRunLabel := "default version", "default version"
	if legacy {
		successLabel, dryRunLabel = "production version", "production (default) version"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	appID := fs.String(flagAppID, "", "GDN application id (required)")
	versionID := fs.String("version-id", "", "version id to make the default version (required)")
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output the result as JSON")
	dryRun := fs.Bool(flagDryRun, false, "print what would change, make no API calls")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, name, "Set the default version for a GDN application.",
		[]string{
			"gdn " + name + " --app-id <id> --version-id <ver>",
			"gdn " + name + " --app-id <id> --version-id <ver> --dry-run",
		},
		helpSection{"Required", []string{
			"--app-id ID             GDN application id",
			"--version-id ID         version to make the default",
			helpLineOrg,
		}},
		helpSection{"Common", []string{
			"--dry-run               print what would change",
			"--json                  output the result as JSON",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if fs.NArg() > 0 {
		return failUsage(fs, "unexpected argument %q", fs.Arg(0))
	}
	if *appID == "" {
		return failMissingAppID(fs)
	}
	if *versionID == "" {
		return failMissingVersionID(fs, *appID)
	}
	if err := requireNGCCreds(*dryRun, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() {
			printCredentialFix(os.Stderr)
		})
	}

	if *dryRun {
		fmt.Printf("[dry-run] would set %s of app %s to %s\n", dryRunLabel, *appID, *versionID)
		return nil
	}

	ctx, stop := signalCtx()
	defer stop()
	portal := newPortal(envOr("NGC_BASE_URL", ""), *apiKey, *org, secureClient)

	// Validate the version belongs to the app so a typo does not silently
	// point the app at a non-existent version.
	versions, err := portal.getAppVersions(ctx, *appID)
	if err != nil {
		return err
	}
	if !versionExists(versions, *versionID) {
		return fmt.Errorf("version %q not found on app %s; run \"gdn app version list --app-id %s\" to see valid version ids", *versionID, *appID, *appID)
	}

	if err := portal.setDefaultVersion(ctx, *appID, *versionID); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(map[string]string{"app_id": *appID, "default_version_id": *versionID})
	}
	fmt.Printf("Set %s of app %s to %s\n", successLabel, *appID, *versionID)
	return nil
}

func versionExists(versions []gdnVersion, id string) bool {
	for _, v := range versions {
		if v.ID == id {
			return true
		}
	}
	return false
}

func printAppList(apps []gdnApp, asJSON, namesOnly bool) error {
	if namesOnly {
		for _, app := range apps {
			fmt.Println(app.Name)
		}
		return nil
	}
	if asJSON {
		items := make([]appListItem, len(apps))
		for i, app := range apps {
			items[i] = appListItem{
				ID:                 app.ID,
				Name:               app.Name,
				DefaultVersionID:   app.DefaultVersionID,
				DefaultVersionName: currentVersionName(&app),
				VersionCount:       app.VersionCount,
				ReservationCount:   app.ReservationCount,
				Reserved:           reservedForList(app.Reserved),
			}
		}
		raw, err := json.MarshalIndent(items, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal application list: %w", err)
		}
		fmt.Println(string(raw))
		return nil
	}
	fmt.Printf("%d application(s):\n", len(apps))
	for _, app := range apps {
		if app.DefaultVersionID == "" {
			fmt.Printf("  - %s (%s)\n", app.Name, app.ID)
		} else {
			label := app.DefaultVersionID
			if name := currentVersionName(&app); name != "" {
				label = fmt.Sprintf("%s (%s)", name, app.DefaultVersionID)
			}
			fmt.Printf("  - %s (%s, default %s)\n", app.Name, app.ID, label)
		}
		fmt.Printf("      reservations: %s\n", reservationSummary(&app))
	}
	return nil
}

func reservedForList(r *reservedEntries) *reservedListEntries {
	if r == nil {
		return nil
	}
	return &reservedListEntries{
		InstanceNames: nonNilStrings(r.InstanceNames),
		CoverageAreas: nonNilStrings(r.CoverageAreas),
	}
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// reservationSummary describes an application's reservations on one line.
// "unknown" means GDN could not read them, which is not the same as none.
func reservationSummary(app *gdnApp) string {
	if app.ReservationCount == nil && app.Reserved == nil {
		return "unknown"
	}
	parts := make([]string, 0, 3)
	if app.ReservationCount != nil {
		parts = append(parts, fmt.Sprintf("%d bound", *app.ReservationCount))
	} else {
		parts = append(parts, "bound count unknown")
	}
	if r := app.Reserved; r != nil {
		if len(r.InstanceNames) > 0 {
			parts = append(parts, "reserved instances "+strings.Join(r.InstanceNames, ", "))
		}
		if len(r.CoverageAreas) > 0 {
			parts = append(parts, "reserved coverage areas "+strings.Join(r.CoverageAreas, ", "))
		}
	} else {
		parts = append(parts, "reserved entries unknown")
	}
	return strings.Join(parts, "; ")
}

// currentVersionName returns the name of the app's current (default) version
// when the app payload embeds it, "" otherwise.
func currentVersionName(app *gdnApp) string {
	if v := app.defaultVersion(); v != nil && v.ID == app.DefaultVersionID {
		return v.VersionName
	}
	return ""
}
