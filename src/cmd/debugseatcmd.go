// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"crypto/rsa"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

const (
	flagSeatID        = "seat-id"
	flagShowPassword  = "show-password"
	flagShowEncrypted = "show-encrypted"
)

const helpLineSeatID = "--seat-id ID            seat to act on (see \"gdn debug-seat list\")"

// helpLineJSONFull is the --json help line shared by every debug-seat
// subcommand that just dumps its result as JSON (no "field-only" variants).
const helpLineJSONFull = "--json                  output full JSON"

// passwordPlaceholder is what an RDP password prints as unless the caller
// asks to see more. Nothing decrypted or revealed without an explicit flag:
// see the debug-seat design discussion for why the encrypted default beats a
// plaintext one.
const passwordPlaceholder = "<encrypted, use --show-password to reveal>"

func newDebugSeatCommand() *cobra.Command {
	seat := newGroupCommand("debug-seat", "Manage GDN debug seats")
	seat.AddCommand(leafCommand("list", "List debug seats for the org", runListDebugSeats))
	seat.AddCommand(leafCommand("get", "Get a single debug seat", runGetDebugSeat))
	seat.AddCommand(leafCommand("coverage-areas", "List coverage areas available for debug seats", runListDebugSeatCoverageAreas))
	seat.AddCommand(leafCommand("capacity", "Get the org's debug seat quota", runGetDebugSeatCapacity))
	seat.AddCommand(leafCommand("config", "Get instance type options for a coverage area", runGetDebugSeatConfig))
	seat.AddCommand(leafCommand("create", "Create a new debug seat", runCreateDebugSeat))
	seat.AddCommand(leafCommand("update", "Extend lifetime or update launch config on a debug seat", runUpdateDebugSeat))
	seat.AddCommand(leafCommand("delete", "Delete a debug seat", runDeleteDebugSeat))
	return seat
}

// registerSeatIDFlag adds the --seat-id flag shared by get/update/delete.
func registerSeatIDFlag(fs *flag.FlagSet) *string {
	return fs.String(flagSeatID, "", "seat id, as shown by \"gdn debug-seat list\" (required)")
}

// requireSeatID validates --seat-id was passed, with the same "list to find
// one" nudge failMissingAppID gives for --app-id.
func requireSeatID(fs *flag.FlagSet, seatID string) error {
	if seatID == "" {
		return failUsageWithFix(fs, "--seat-id is required", func() {
			printCommandHints(os.Stderr, "Fix",
				commandHint{Text: "List debug seats to find a seat id", Command: "gdn debug-seat list"},
			)
		})
	}
	return nil
}

func newDebugSeatClientFromFlags(apiKey, org string) *debugSeatClient {
	return newDebugSeat(envOr("NGC_BASE_URL", ""), apiKey, org, http.DefaultClient)
}

// --- list --------------------------------------------------------------

func runListDebugSeats(args []string) error {
	fs := flag.NewFlagSet("debug-seat list", flag.ContinueOnError)
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output the seat list as JSON")
	showPassword := fs.Bool(flagShowPassword, false, "decrypt and show RDP passwords (requires a locally stored or --private-key-file private key)")
	showEncrypted := fs.Bool(flagShowEncrypted, false, "show the raw encrypted RDP password instead of the placeholder")
	privateKeyFile := fs.String("private-key-file", "", "decrypt RDP passwords using this private key instead of the auto-detected local one")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "debug-seat list", "List debug seats for the org.",
		[]string{
			"gdn debug-seat list",
			"gdn debug-seat list --json",
		},
		helpSection{"Required", []string{helpLineOrg}},
		helpSection{"Common", []string{helpLineJSONFull}},
		helpSection{"Advanced", []string{
			"--show-password         decrypt and print RDP passwords",
			"--show-encrypted        print the raw encrypted RDP password",
			"--private-key-file PATH decrypt using this key instead of the local store",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if err := requireNGCCreds(false, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() { printCredentialFix(os.Stderr) })
	}

	ctx, stop := signalCtx()
	defer stop()
	c := newDebugSeatClientFromFlags(*apiKey, *org)
	seats, err := c.listDebugSeats(ctx)
	if err != nil {
		return err
	}
	views, err := buildDebugSeatViews(seats, *showPassword, *showEncrypted, *privateKeyFile)
	if err != nil {
		return err
	}
	return printDebugSeatList(views, *asJSON, *showPassword || *showEncrypted)
}

// --- get -----------------------------------------------------------------

// handleDebugSeatRdpFlags services --rdp-file / --rdp-connect for `get`: it
// is a no-op unless at least one was passed.
func handleDebugSeatRdpFlags(seat debugSeat, rdpFile bool, rdpFilePath string, rdpConnect bool) error {
	if !rdpFile && !rdpConnect {
		return nil
	}
	target, err := rdpTargetFromSeat(seat)
	if err != nil {
		return err
	}
	if rdpFile {
		path, err := writeRdpFile(target, rdpFilePath)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Wrote RDP file to %s\n", path)
	}
	if rdpConnect {
		if err := launchRdpConnection(target); err != nil {
			return fmt.Errorf("launch RDP client: %w", err)
		}
		fmt.Fprintln(os.Stderr, "Launching RDP client...")
	}
	return nil
}

func runGetDebugSeat(args []string) error {
	fs := flag.NewFlagSet("debug-seat get", flag.ContinueOnError)
	seatID := registerSeatIDFlag(fs)
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output the seat as JSON")
	showPassword := fs.Bool(flagShowPassword, false, "decrypt and show the RDP password (requires a locally stored or --private-key-file private key)")
	showEncrypted := fs.Bool(flagShowEncrypted, false, "show the raw encrypted RDP password instead of the placeholder")
	privateKeyFile := fs.String("private-key-file", "", "decrypt the RDP password using this key instead of the auto-detected local one")
	rdpFile := fs.Bool("rdp-file", false, "write a .rdp file for this seat's RDP connection (no password embedded, matching the web portal)")
	rdpFilePath := fs.String("rdp-file-path", "", "destination for --rdp-file (default: RDP_<zone>_<seat-id>_<user>.rdp in the current directory)")
	rdpConnect := fs.Bool("rdp-connect", false, "launch the local RDP client for this seat")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "debug-seat get", "Get a single debug seat's status and connection details.",
		[]string{
			"gdn debug-seat get --seat-id <id>",
			"gdn debug-seat get --seat-id <id> --show-password",
			"gdn debug-seat get --seat-id <id> --rdp-connect",
		},
		helpSection{"Required", []string{helpLineSeatID, helpLineOrg}},
		helpSection{"Common", []string{
			helpLineJSONFull,
			"--show-password         decrypt and print the RDP password",
			"--rdp-connect           launch the local RDP client for this seat",
			"--rdp-file              write a .rdp file for this seat",
		}},
		helpSection{"Advanced", []string{
			"--show-encrypted        print the raw encrypted RDP password",
			"--private-key-file PATH decrypt using this key instead of the local store",
			"--rdp-file-path PATH    destination for --rdp-file (default: RDP_<zone>_<seat-id>_<user>.rdp)",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if err := requireSeatID(fs, *seatID); err != nil {
		return err
	}
	if err := requireNGCCreds(false, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() { printCredentialFix(os.Stderr) })
	}

	ctx, stop := signalCtx()
	defer stop()
	seat, err := newDebugSeatClientFromFlags(*apiKey, *org).getDebugSeat(ctx, *seatID)
	if err != nil {
		return err
	}

	if err := handleDebugSeatRdpFlags(*seat, *rdpFile, *rdpFilePath, *rdpConnect); err != nil {
		return err
	}

	view, err := buildDebugSeatView(*seat, *showPassword, *showEncrypted, *privateKeyFile)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(view)
	}
	printDebugSeatDetail(view)
	return nil
}

// --- coverage-areas / capacity / config ---------------------------------

const helpLineCoverageArea = "--coverage-area ID      coverage area (see \"gdn debug-seat coverage-areas\")"

func runListDebugSeatCoverageAreas(args []string) error {
	fs := flag.NewFlagSet("debug-seat coverage-areas", flag.ContinueOnError)
	appID := fs.String("app-id", "", "also report whether each coverage area has a pre-warmed pool for this app")
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output the coverage area list as JSON")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "debug-seat coverage-areas", "List coverage areas where the org can create a debug seat.",
		[]string{
			"gdn debug-seat coverage-areas",
			"gdn debug-seat coverage-areas --app-id app-1",
		},
		helpSection{"Required", []string{helpLineOrg}},
		helpSection{"Common", []string{
			"--app-id ID             report pre-warmed pool availability for this app",
			helpLineJSONFull,
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if err := requireNGCCreds(false, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() { printCredentialFix(os.Stderr) })
	}

	ctx, stop := signalCtx()
	defer stop()
	areas, err := newDebugSeatClientFromFlags(*apiKey, *org).listCoverageAreas(ctx, *appID)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(areas)
	}
	if len(areas) == 0 {
		fmt.Println("no coverage areas available")
		return nil
	}
	fmt.Printf("%d coverage area(s):\n", len(areas))
	for _, a := range areas {
		line := fmt.Sprintf("  - %s (os: %s)", a.ID, strings.Join(a.OsTypes, ", "))
		if a.PrewarmAvailable != nil {
			line += fmt.Sprintf(" prewarm: %t", *a.PrewarmAvailable)
		}
		fmt.Println(line)
	}
	return nil
}

func runGetDebugSeatCapacity(args []string) error {
	fs := flag.NewFlagSet("debug-seat capacity", flag.ContinueOnError)
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output capacity as JSON")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "debug-seat capacity", "Get the org's debug seat quota.",
		[]string{"gdn debug-seat capacity"},
		helpSection{"Required", []string{helpLineOrg}},
		helpSection{"Common", []string{helpLineJSONFull}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if err := requireNGCCreds(false, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() { printCredentialFix(os.Stderr) })
	}

	ctx, stop := signalCtx()
	defer stop()
	orgCap, err := newDebugSeatClientFromFlags(*apiKey, *org).getOrgCapacity(ctx)
	if err != nil {
		return err
	}
	if orgCap == nil {
		return fmt.Errorf("debug seat capacity is unavailable for org %s", *org)
	}
	if *asJSON {
		return printJSON(orgCap)
	}
	fmt.Printf("%d/%d debug seat(s) available\n", orgCap.Available, orgCap.Capacity)
	return nil
}

func runGetDebugSeatConfig(args []string) error {
	fs := flag.NewFlagSet("debug-seat config", flag.ContinueOnError)
	coverageArea := fs.String(flagCoverageArea, "", "coverage area to get instance type options for (required)")
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output config as JSON")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "debug-seat config", "Get available instance types for a debug seat coverage area.",
		[]string{"gdn debug-seat config --coverage-area <id>"},
		helpSection{"Required", []string{helpLineCoverageArea, helpLineOrg}},
		helpSection{"Common", []string{helpLineJSONFull}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if *coverageArea == "" {
		return failUsageWithFix(fs, "--coverage-area is required", func() {
			printCommandHints(os.Stderr, "Fix", commandHint{Text: "List coverage areas", Command: "gdn debug-seat coverage-areas"})
		})
	}
	if err := requireNGCCreds(false, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() { printCredentialFix(os.Stderr) })
	}

	ctx, stop := signalCtx()
	defer stop()
	cfg, err := newDebugSeatClientFromFlags(*apiKey, *org).getCoverageAreaConfig(ctx, *coverageArea)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(cfg)
	}
	if !cfg.Enabled {
		fmt.Printf("instance types in coverage area %s cannot be determined right now\n", *coverageArea)
		return nil
	}
	fmt.Printf("%d instance type(s) in coverage area %s:\n", len(cfg.InstanceTypes), *coverageArea)
	for _, it := range cfg.InstanceTypes {
		line := fmt.Sprintf("  - %s (os: %s)", it.ID, strings.Join(it.OsTypes, ", "))
		if !it.Enabled {
			line += " unavailable"
		}
		fmt.Println(line)
	}
	return nil
}

// --- create ----------------------------------------------------------------

func runCreateDebugSeat(args []string) error {
	fs := flag.NewFlagSet("debug-seat create", flag.ContinueOnError)
	name := fs.String("name", "", "seat name (required)")
	coverageArea := fs.String(flagCoverageArea, "", "coverage area to create the seat in (required, see \"gdn debug-seat coverage-areas\")")
	instanceType := fs.String("instance-type", "", "instance type (required, see \"gdn debug-seat config\")")
	appVersion := fs.String("app-version", "", "app to stream, as <app-id>:<version> (required)")
	sshEnabled := fs.Bool("ssh-enabled", false, "enable SSH access on the seat")
	sshKey := fs.String("ssh-key", "", "SSH public key to authorize (used with --ssh-enabled)")
	launchConfigJSON := fs.String("launch-config", "", "launch config as JSON (inline, @file, or - for stdin)")
	vmLifetime := fs.Int("vm-lifetime", 0, "initial seat lifetime in hours (0 = DAS default)")
	securityProfile := fs.String("security-profile", "", "security posture: open | default")
	osType := fs.String("os-type", "", "seat OS: Windows | Linux (default Windows; Linux needs --ssh-enabled and --ssh-key)")
	requirePrewarm := fs.Bool("require-prewarm", false, "create only on a pre-warmed pool for the app, failing instead of falling back")
	jwkFile := fs.String("jwk-file", "", "public JWK file to use as the RDP passwordKey instead of an auto-generated key pair")
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output the result as JSON")
	dryRun := fs.Bool(flagDryRun, false, "print what would be created, make no API calls")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "debug-seat create", "Create a new GDN debug seat.",
		[]string{
			"gdn debug-seat create --name my-seat --coverage-area us-east --instance-type l40s --app-version app-1:1.0.0",
			"gdn debug-seat create --name my-seat --coverage-area us-east --instance-type l40s --app-version app-1:1.0.0 --ssh-enabled --ssh-key \"$(cat ~/.ssh/id_ed25519.pub)\"",
			"gdn debug-seat create --name my-seat --coverage-area us-east --instance-type l40s --app-version app-1:1.0.0 --os-type Linux --ssh-enabled --ssh-key \"$(cat ~/.ssh/id_ed25519.pub)\"",
		},
		helpSection{"Required", []string{
			"--name NAME             seat name",
			helpLineCoverageArea,
			"--instance-type TYPE    instance type",
			"--app-version REF       app to stream, as <app-id>:<version>",
			helpLineOrg,
		}},
		helpSection{"Common", []string{
			"--ssh-enabled           enable SSH access",
			"--ssh-key KEY           SSH public key to authorize",
			"--os-type OS            Windows | Linux (default Windows)",
			"--require-prewarm       fail unless a pre-warmed pool for the app is available",
			"--dry-run               print what would be created, make no API calls",
			"--json                  output the result as JSON",
		}},
		helpSection{"Advanced", []string{
			"--launch-config JSON    launch config as JSON (inline, @file, or -)",
			"--vm-lifetime HOURS     initial seat lifetime in hours",
			"--security-profile P    open | default",
			"--jwk-file PATH         use this public JWK instead of an auto-generated key pair",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}

	required := map[string]string{
		"name": *name, flagCoverageArea: *coverageArea, "instance-type": *instanceType, "app-version": *appVersion,
	}
	if missing := missingFlags(required); len(missing) > 0 {
		return failUsage(fs, "%s", formatMissingFlagsError(missing))
	}
	appVer, err := parseAppVersionRef(*appVersion)
	if err != nil {
		return failUsage(fs, "%v", err)
	}
	seatOS, err := validateDebugSeatPlacement(*osType, *requirePrewarm, *sshEnabled, *sshKey)
	if err != nil {
		return failUsage(fs, "%v", err)
	}
	launchConfig, err := parseDebugSeatLaunchConfigFlag(*launchConfigJSON)
	if err != nil {
		return err
	}
	if err := requireNGCCreds(*dryRun, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() { printCredentialFix(os.Stderr) })
	}

	req := createDebugSeatReq{
		Name:            *name,
		CoverageArea:    *coverageArea,
		InstanceType:    *instanceType,
		AppVersion:      appVer,
		OsType:          seatOS,
		RequirePrewarm:  *requirePrewarm,
		SSHEnabled:      *sshEnabled,
		SSHKey:          *sshKey,
		LaunchConfig:    launchConfig,
		VmLifetime:      *vmLifetime,
		SecurityProfile: *securityProfile,
	}

	passwordKey, generatedKey, err := resolveCreateDebugSeatPasswordKey(*jwkFile, *dryRun)
	if err != nil {
		return err
	}
	req.PasswordKey = passwordKey

	if *dryRun {
		printCreateDebugSeatDryRun(req)
		return nil
	}

	ctx, stop := signalCtx()
	defer stop()
	resp, err := newDebugSeatClientFromFlags(*apiKey, *org).createDebugSeat(ctx, req)
	if err != nil {
		return err
	}
	if seatOS == "Linux" {
		// Linux seats have no RDP credential, so there is no password to decrypt.
		generatedKey = nil
	}
	return reportCreatedDebugSeat(*name, resp, generatedKey, *asJSON)
}

// validateDebugSeatPlacement checks --os-type and --require-prewarm against
// the create flags they depend on, and returns the OS in the service's
// spelling ("" when not set).
func validateDebugSeatPlacement(osType string, requirePrewarm, sshEnabled bool, sshKey string) (string, error) {
	var seatOS string
	switch {
	case osType == "":
	case strings.EqualFold(osType, "windows"):
		seatOS = "Windows"
	case strings.EqualFold(osType, "linux"):
		seatOS = "Linux"
	default:
		return "", fmt.Errorf("invalid --os-type %q: expected Windows or Linux", osType)
	}
	if seatOS == "Linux" && (!sshEnabled || sshKey == "") {
		return "", errors.New("--os-type Linux requires --ssh-enabled and --ssh-key")
	}
	if requirePrewarm && seatOS == "Linux" {
		return "", errors.New("--require-prewarm is not available for Linux seats")
	}
	return seatOS, nil
}

// parseDebugSeatLaunchConfigFlag parses --launch-config, returning nil (not
// an empty config) when the flag was not passed, so create's request omits
// the field rather than sending an empty object.
func parseDebugSeatLaunchConfigFlag(raw string) (*debugSeatLaunchConfig, error) {
	if raw == "" {
		return nil, nil
	}
	var lc debugSeatLaunchConfig
	if err := loadJSONInto(raw, "--launch-config", &lc); err != nil {
		return nil, err
	}
	return &lc, nil
}

// resolveCreateDebugSeatPasswordKey picks the RDP passwordKey for create: a
// user-supplied --jwk-file wins; otherwise a fresh key pair is generated
// (skipped on a dry run, which has no seat id to store the private key against).
func resolveCreateDebugSeatPasswordKey(jwkFile string, dryRun bool) (string, *rsa.PrivateKey, error) {
	if jwkFile != "" {
		pubJWK, err := readJWKFile(jwkFile)
		if err != nil {
			return "", nil, err
		}
		return pubJWK, nil, nil
	}
	if dryRun {
		return "", nil, nil
	}
	pub, priv, err := generateRdpKeyPair()
	if err != nil {
		return "", nil, err
	}
	pubJSON, err := json.Marshal(pub)
	if err != nil {
		return "", nil, fmt.Errorf("marshal RDP public key: %w", err)
	}
	return string(pubJSON), priv, nil
}

// reportCreatedDebugSeat stores a generated RDP private key (if any) and
// prints the create result.
func reportCreatedDebugSeat(name string, resp *createDebugSeatResp, generatedKey *rsa.PrivateKey, asJSON bool) error {
	if generatedKey != nil {
		if err := storeRdpPrivateKey(resp.ID, generatedKey); err != nil {
			// The seat was created; losing the key means the caller cannot
			// decrypt its RDP password later, but the create itself
			// succeeded and should not be reported as a failure.
			fmt.Fprintf(os.Stderr, "warning: seat created, but failed to store its RDP private key: %v\n", err)
			fmt.Fprintf(os.Stderr, "warning: the RDP password for %s cannot be decrypted by this CLI\n", resp.ID)
		}
	}

	if asJSON {
		return printJSON(resp)
	}
	fmt.Printf("Created debug seat %s\n", name)
	fmt.Printf("  Seat id: %s\n", resp.ID)
	fmt.Printf("  Status:  %s\n", resp.Status)
	if resp.Prewarmed {
		fmt.Println("  Placed on a pre-warmed pool")
	}
	if generatedKey != nil {
		fmt.Printf("  RDP private key stored; run \"gdn debug-seat get --seat-id %s --show-password\" once the seat is ready.\n", resp.ID)
	}
	return nil
}

func printCreateDebugSeatDryRun(req createDebugSeatReq) {
	fmt.Printf("[dry-run] would create debug seat %q:\n", req.Name)
	fmt.Printf("  coverage-area: %s\n", req.CoverageArea)
	fmt.Printf("  instance-type: %s\n", req.InstanceType)
	fmt.Printf("  app-version: %s:%s\n", req.AppVersion.AppID, req.AppVersion.Version)
	if req.OsType != "" {
		fmt.Printf("  os-type: %s\n", req.OsType)
	}
	fmt.Printf("  ssh-enabled: %t\n", req.SSHEnabled)
	if req.RequirePrewarm {
		fmt.Println("  require-prewarm: true")
	}
	if req.VmLifetime > 0 {
		fmt.Printf("  vm-lifetime: %dh\n", req.VmLifetime)
	}
	if req.SecurityProfile != "" {
		fmt.Printf("  security-profile: %s\n", req.SecurityProfile)
	}
	if req.PasswordKey != "" {
		fmt.Println("  password-key: (from --jwk-file)")
	} else {
		fmt.Println("  password-key: (would auto-generate a key pair)")
	}
}

// parseAppVersionRef parses "<app-id>:<version>" for --app-version.
func parseAppVersionRef(s string) (debugSeatAppVersion, error) {
	appID, version, ok := strings.Cut(strings.TrimSpace(s), ":")
	appID, version = strings.TrimSpace(appID), strings.TrimSpace(version)
	if !ok || appID == "" || version == "" {
		return debugSeatAppVersion{}, fmt.Errorf("invalid --app-version %q: expected <app-id>:<version>", s)
	}
	return debugSeatAppVersion{AppID: appID, Version: version}, nil
}

// --- update ------------------------------------------------------------

func runUpdateDebugSeat(args []string) error {
	fs := flag.NewFlagSet("debug-seat update", flag.ContinueOnError)
	seatID := registerSeatIDFlag(fs)
	extendBy := fs.Int64("extend-by", 0, "extend the seat's lifetime by this many seconds, rounded up to whole hours")
	allowClientIP := fs.Bool("allow-client-ip", false, "whitelist the caller's current public IP on the seat's RDP access routes")
	launchConfigJSON := fs.String("launch-config", "", "launch config as JSON (inline, @file, or - for stdin)")
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	asJSON := fs.Bool("json", false, "output the result as JSON")
	dryRun := fs.Bool(flagDryRun, false, "print what would change, make no API calls")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "debug-seat update", "Extend a debug seat's lifetime and/or update its launch config. Only the flags you pass are sent.",
		[]string{
			"gdn debug-seat update --seat-id <id> --extend-by 3600",
			"gdn debug-seat update --seat-id <id> --allow-client-ip",
		},
		helpSection{"Required", []string{helpLineSeatID, helpLineOrg}},
		helpSection{"Common", []string{
			"--extend-by SECONDS     extend the seat's lifetime (rounded up to whole hours)",
			"--allow-client-ip       whitelist the caller's current public IP for RDP",
			"--dry-run               print what would change, make no API calls",
		}},
		helpSection{"Advanced", []string{
			"--launch-config JSON    launch config as JSON (inline, @file, or -)",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if err := requireSeatID(fs, *seatID); err != nil {
		return err
	}

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	req := updateDebugSeatReq{}
	if set["extend-by"] {
		v := *extendBy
		req.ExtendBy = &v
		warnExtendByRounding(v)
	}
	if set["allow-client-ip"] {
		v := *allowClientIP
		req.AllowClientIP = &v
	}
	if *launchConfigJSON != "" {
		var lc debugSeatLaunchConfig
		if err := loadJSONInto(*launchConfigJSON, "--launch-config", &lc); err != nil {
			return err
		}
		req.LaunchConfig = &lc
	}
	if req.ExtendBy == nil && req.AllowClientIP == nil && req.LaunchConfig == nil {
		return failUsage(fs, "no fields to update; pass at least one of --extend-by, --allow-client-ip, --launch-config")
	}

	if err := requireNGCCreds(*dryRun, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() { printCredentialFix(os.Stderr) })
	}

	ctx, stop := signalCtx()
	defer stop()
	if *dryRun {
		printUpdateDebugSeatDryRun(*seatID, req)
		return nil
	}

	resp, err := newDebugSeatClientFromFlags(*apiKey, *org).updateDebugSeat(ctx, *seatID, req)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(resp)
	}
	printUpdatedDebugSeat(resp, req)
	return nil
}

func printUpdatedDebugSeat(resp *updateDebugSeatResp, req updateDebugSeatReq) {
	fmt.Printf("Updated debug seat %s\n", resp.ID)
	if resp.ExpiresAt != "" {
		fmt.Printf("  Expires: %s\n", resp.ExpiresAt)
	}
	if resp.UserIP != "" {
		fmt.Printf("  Allowed client IP: %s\n", resp.UserIP)
	}
	if req.AllowClientIP != nil && *req.AllowClientIP {
		fmt.Printf("  The seat's RDP and SSH ports can change; run \"gdn debug-seat get --seat-id %s\" for the current ports and rewrite any saved .rdp file with --rdp-file.\n", resp.ID)
	}
}

// warnExtendByRounding warns when --extend-by is not a whole number of hours,
// since the service rounds the extension up to whole hours.
func warnExtendByRounding(seconds int64) {
	if seconds > 0 && seconds%3600 != 0 {
		warnf("--extend-by %d is rounded up to %dh by the service", seconds, (seconds+3599)/3600)
	}
}

func printUpdateDebugSeatDryRun(seatID string, req updateDebugSeatReq) {
	fmt.Printf("[dry-run] would update debug seat %s:\n", seatID)
	if req.ExtendBy != nil {
		fmt.Printf("  extend-by: %ds\n", *req.ExtendBy)
	}
	if req.AllowClientIP != nil {
		fmt.Printf("  allow-client-ip: %t\n", *req.AllowClientIP)
	}
	if req.LaunchConfig != nil {
		fmt.Println("  launch-config: (from --launch-config)")
	}
}

// --- delete ------------------------------------------------------------

func runDeleteDebugSeat(args []string) error {
	fs := flag.NewFlagSet("debug-seat delete", flag.ContinueOnError)
	seatID := registerSeatIDFlag(fs)
	apiKey := ngcAPIKeyFromEnv()
	org := fs.String("org", envOr("NGC_ORG", ""), usageOrg)
	yes := fs.Bool("yes", false, "skip the confirmation prompt")
	dryRun := fs.Bool(flagDryRun, false, "print what would be deleted, make no API calls")
	hideFlagDefaults(fs, "org")
	fs.Usage = commandHelpWithExamples(fs, "debug-seat delete", "Delete a debug seat and terminate its VM.",
		[]string{
			"gdn debug-seat delete --seat-id <id>",
			"gdn debug-seat delete --seat-id <id> --yes",
		},
		helpSection{"Required", []string{helpLineSeatID, helpLineOrg}},
		helpSection{"Common", []string{
			"--yes                   skip the confirmation prompt",
			"--dry-run               print what would be deleted, make no API calls",
		}},
	)
	if err := fs.Parse(args); err != nil {
		return ignoreHelp(err)
	}
	if err := requireSeatID(fs, *seatID); err != nil {
		return err
	}
	if err := requireNGCCreds(*dryRun, *apiKey, *org); err != nil {
		return failUsageWithFix(fs, err.Error(), func() { printCredentialFix(os.Stderr) })
	}

	if *dryRun {
		fmt.Printf("[dry-run] would delete debug seat %s\n", *seatID)
		return nil
	}

	ok, err := confirmDelete(*yes, fmt.Sprintf("debug seat %s", *seatID))
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	ctx, stop := signalCtx()
	defer stop()
	fmt.Fprintf(os.Stderr, "Deleting debug seat %s; this can take a minute...\n", *seatID)
	if err := newDebugSeatClientFromFlags(*apiKey, *org).deleteDebugSeat(ctx, *seatID); err != nil {
		return err
	}
	fmt.Printf("Deleted debug seat %s\n", *seatID)
	return nil
}

// --- output --------------------------------------------------------------

// debugSeatView is the printable/JSON shape of a debug seat, with RDP
// passwords masked or decrypted per the caller's --show-* flags.
type debugSeatView struct {
	SeatID       string                   `json:"seat_id"`
	Name         string                   `json:"name"`
	Status       string                   `json:"status"`
	CoverageArea string                   `json:"coverage_area,omitempty"`
	OsType       string                   `json:"os_type,omitempty"`
	Prewarmed    bool                     `json:"prewarmed,omitempty"`
	InstanceType string                   `json:"instance_type,omitempty"`
	AppID        string                   `json:"app_id,omitempty"`
	AppVersion   string                   `json:"app_version,omitempty"`
	CreatedAt    string                   `json:"created_at,omitempty"`
	ExpiresAt    string                   `json:"expires_at,omitempty"`
	RdpHost      string                   `json:"rdp_host,omitempty"`
	SSHHost      string                   `json:"ssh_host,omitempty"`
	Connection   *debugSeatConnectionView `json:"connection,omitempty"`
	SetupError   *debugSeatSetupError     `json:"setup_error,omitempty"`
	LaunchConfig debugSeatLaunchConfig    `json:"launch_config,omitempty"`
}

type debugSeatConnectionView struct {
	AccessIP       string                       `json:"access_ip,omitempty"`
	AccessName     string                       `json:"access_name,omitempty"`
	SSHPort        int                          `json:"ssh_port,omitempty"`
	SSHUser        string                       `json:"ssh_user,omitempty"`
	RDPPort        int                          `json:"rdp_port,omitempty"`
	RdpCredentials []debugSeatRdpCredentialView `json:"rdp_credentials,omitempty"`
}

type debugSeatRdpCredentialView struct {
	User     string `json:"user"`
	Password string `json:"password"`
}

// buildDebugSeatView renders one seat, resolving a private key for password
// display only if the seat actually carries RDP credentials to show.
func buildDebugSeatView(seat debugSeat, showPassword, showEncrypted bool, privateKeyFile string) (debugSeatView, error) {
	view := debugSeatView{
		SeatID:       seat.ID,
		Name:         seat.Name,
		Status:       seat.Status,
		CoverageArea: seat.CoverageArea,
		OsType:       seat.OsType,
		Prewarmed:    seat.Prewarmed,
		InstanceType: seat.InstanceType,
		AppID:        seat.AppVersion.AppID,
		AppVersion:   seat.AppVersion.Version,
		CreatedAt:    seat.CreatedAt,
		ExpiresAt:    seat.ExpiresAt,
		RdpHost:      seat.RdpHost,
		SSHHost:      seat.SSHHost,
		SetupError:   seat.SetupError,
		LaunchConfig: seat.LaunchConfig,
	}
	if seat.Connection == nil {
		return view, nil
	}
	conn := &debugSeatConnectionView{
		AccessIP:   seat.Connection.AccessIP,
		AccessName: seat.Connection.AccessName,
		SSHPort:    seat.Connection.SSHPort,
		SSHUser:    seat.Connection.SSHUser,
		RDPPort:    seat.Connection.RDPPort,
	}
	var priv *rsa.PrivateKey
	if showPassword && len(seat.Connection.RdpCredentials) > 0 {
		var err error
		priv, err = resolveRdpPrivateKey(seat.ID, privateKeyFile)
		if err != nil {
			return debugSeatView{}, err
		}
	}
	for _, cred := range seat.Connection.RdpCredentials {
		password := passwordPlaceholder
		switch {
		case showPassword:
			plain, err := decryptRdpPassword(priv, cred.Password)
			if err != nil {
				return debugSeatView{}, fmt.Errorf("decrypt RDP password for seat %s: %w", seat.ID, err)
			}
			password = plain
		case showEncrypted:
			password = cred.Password
		}
		conn.RdpCredentials = append(conn.RdpCredentials, debugSeatRdpCredentialView{User: cred.User, Password: password})
	}
	view.Connection = conn
	return view, nil
}

func buildDebugSeatViews(seats []debugSeat, showPassword, showEncrypted bool, privateKeyFile string) ([]debugSeatView, error) {
	views := make([]debugSeatView, len(seats))
	for i, seat := range seats {
		v, err := buildDebugSeatView(seat, showPassword, showEncrypted, privateKeyFile)
		if err != nil {
			return nil, err
		}
		views[i] = v
	}
	return views, nil
}

// resolveRdpPrivateKey finds the private key to decrypt a seat's RDP
// password: an explicit --private-key-file wins; otherwise the local store
// keyed by seat id is checked. A missing key is a clear error rather than a
// silent fallback to the placeholder, since the caller explicitly asked to
// see the password.
func resolveRdpPrivateKey(seatID, privateKeyFile string) (*rsa.PrivateKey, error) {
	if privateKeyFile != "" {
		key, err := loadRdpPrivateKeyFile(privateKeyFile)
		if err != nil {
			return nil, err
		}
		return key, nil
	}
	key, err := loadRdpPrivateKey(seatID)
	if err != nil {
		return nil, err
	}
	if key == nil {
		return nil, fmt.Errorf(
			"no local RDP private key found for seat %s; it may have been created on another machine or with --jwk-file. "+
				"Pass --private-key-file to decrypt with a specific key, or use --show-encrypted to see the raw encrypted value",
			seatID,
		)
	}
	return key, nil
}

// printDebugSeatList prints one line per seat. showCredentials adds each
// seat's RDP credentials under it, for --show-password and --show-encrypted.
func printDebugSeatList(views []debugSeatView, asJSON, showCredentials bool) error {
	if asJSON {
		return printJSON(views)
	}
	fmt.Printf("%d debug seat(s):\n", len(views))
	for _, v := range views {
		label := v.Name
		if v.Status != "" {
			label = fmt.Sprintf("%s [%s]", label, v.Status)
		}
		fmt.Printf("  - %s (seat-id=%s)\n", label, v.SeatID)
		if showCredentials && v.Connection != nil {
			for _, cred := range v.Connection.RdpCredentials {
				fmt.Printf("      RDP credential: %s / %s\n", cred.User, cred.Password)
			}
		}
	}
	return nil
}

func printDebugSeatDetail(v debugSeatView) {
	fmt.Printf("Debug seat %s\n", v.Name)
	fmt.Printf("  Seat id:       %s\n", v.SeatID)
	fmt.Printf("  Status:        %s\n", v.Status)
	if v.CoverageArea != "" {
		fmt.Printf("  Coverage area: %s\n", v.CoverageArea)
	}
	if v.InstanceType != "" {
		fmt.Printf("  Instance:      %s\n", v.InstanceType)
	}
	if v.OsType != "" {
		fmt.Printf("  OS:            %s\n", v.OsType)
	}
	if v.Prewarmed {
		fmt.Println("  Prewarmed:     yes")
	}
	if v.AppID != "" {
		fmt.Printf("  App:           %s:%s\n", v.AppID, v.AppVersion)
	}
	if v.CreatedAt != "" {
		fmt.Printf("  Created:       %s\n", v.CreatedAt)
	}
	if v.ExpiresAt != "" {
		fmt.Printf("  Expires:       %s\n", v.ExpiresAt)
	}
	if v.SetupError != nil {
		fmt.Printf("  Setup error:   [%d] %s\n", v.SetupError.ErrorCode, v.SetupError.Message)
	}
	if len(v.LaunchConfig) > 0 {
		if raw, err := json.Marshal(v.LaunchConfig); err == nil {
			fmt.Printf("  Launch config: %s\n", raw)
		}
	}
	if v.Connection != nil {
		printDebugSeatConnection(*v.Connection)
	}
}

func printDebugSeatConnection(c debugSeatConnectionView) {
	fmt.Println("  Connection:")
	if c.AccessIP != "" {
		fmt.Printf("    Access IP:  %s\n", c.AccessIP)
	}
	if c.AccessName != "" {
		fmt.Printf("    Access:     %s\n", c.AccessName)
	}
	if c.RDPPort != 0 {
		fmt.Printf("    RDP port:   %d\n", c.RDPPort)
	}
	if c.SSHPort != 0 {
		fmt.Printf("    SSH port:   %d (user %s)\n", c.SSHPort, c.SSHUser)
	}
	for _, cred := range c.RdpCredentials {
		fmt.Printf("    RDP credential: %s / %s\n", cred.User, cred.Password)
	}
}
