package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nibzard/ohya/internal/cloudclient"
	"github.com/nibzard/ohya/internal/replica"
)

var cloudSpec = commandSpec{
	name:        "ohya cloud",
	synopsis:    "manage Ohya Cloud enrollment, status, migration, and export",
	usageLine:   "ohya cloud <command> [flags]",
	description: "Connects a local ohya installation to a managed Ohya Cloud hub, checks enrollment and hub status, migrates an existing hub, and exports verified standalone databases back to self-hosting.",
	argsTitle:   "Commands",
	args: `estimate  inspect local history size, cloud quota, region, and price before enrollment
enroll    start a cloud checkout session and print pending enrollment details
poll      poll enrollment status with a bearer token from an env var
status    inspect remote managed hub status and backup lag
replica   enroll and sync an offline copy of a managed hub
export    download and verify a standalone hub archive
migrate   move a self-hosted hub into Ohya Cloud in resumable steps`,
	examples: []string{
		"ohya cloud estimate --endpoint https://cloud.ohya.example",
		"ohya cloud enroll --account dev@example.com --plan standard_monthly --endpoint https://cloud.ohya.example --json",
	},
}

func runCloudCommand(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		writeUsage(stdout, cloudSpec, nil)
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "estimate":
		return runCloudEstimate(rest, stdout, stderr)
	case "enroll":
		return runCloudEnroll(rest, stdout, stderr)
	case "poll":
		return runCloudPoll(rest, stdout, stderr)
	case "replica":
		return runCloudReplica(rest, stdout, stderr)
	case "status":
		return runCloudStatus(rest, stdout, stderr)
	case "export":
		return runCloudExport(rest, stdout, stderr)
	case "migrate":
		return runCloudMigrate(rest, stdout, stderr)
	default:
		return usageError{cmd: "ohya cloud", msg: fmt.Sprintf("unknown cloud subcommand %q", cmd)}
	}
}

const cloudEndpointUsage = "Ohya Cloud base `url` (or OHYA_CLOUD_URL): https is required, and http is accepted for a loopback IP address only"

func cloudEndpointFlag(c *commandFlagSet, endpoint string) (string, error) {
	if endpoint == "" {
		endpoint = os.Getenv("OHYA_CLOUD_URL")
	}
	if strings.TrimSpace(endpoint) == "" {
		return "", c.usageErrorf("cloud endpoint is required via --endpoint or OHYA_CLOUD_URL")
	}
	return endpoint, nil
}

var cloudEstimateSpec = commandSpec{
	name:        "ohya cloud estimate",
	synopsis:    "estimate cloud quota fit and migration size",
	usageLine:   "ohya cloud estimate [flags]",
	description: "Measures the local hub database and fetches region, the price of each plan with its tax disclosure, quota, and retention disclosure before checkout.",
	examples:    []string{"ohya cloud estimate --endpoint https://cloud.ohya.example --json"},
}

func runCloudEstimate(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	c := newCommandFlags(cloudEstimateSpec)
	endpoint := c.fs.String("endpoint", "", cloudEndpointUsage)
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"), "local hub database `path`")
	plan := c.fs.String("plan", "standard_monthly", "plan `id`")
	asJSON := c.fs.Bool("json", false, "print one JSON object")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	ep, err := cloudEndpointFlag(c, *endpoint)
	if err != nil {
		return err
	}
	cl, err := cloudclient.New(ep)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudEstimateSpec.name, err)
	}
	est, err := cl.Estimate(context.Background(), *db, *plan)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudEstimateSpec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, cloudEstimateSpec.name, est)
	}
	tax := ""
	if est.Plan.TaxInclusive {
		tax = " (tax inclusive)"
	}
	fmt.Fprintf(stdout, "region=%s plan=%s price=%d %s%s quota=%d local=%d est_transfer=%d fits_quota=%v\n",
		est.Region, est.Plan.ID, est.Plan.PriceCents, est.Plan.Currency, tax, est.Plan.QuotaBytes, est.LocalBytes, est.EstimatedTransferBytes, est.FitsQuota)
	return nil
}

var cloudEnrollSpec = commandSpec{
	name:        "ohya cloud enroll",
	synopsis:    "create a hosted checkout enrollment",
	usageLine:   "ohya cloud enroll [flags]",
	description: "Creates a pending cloud enrollment and returns checkout URL, region, price, and opaque enrollment ID. An account that has a hub needs its owner token in --token-env.",
	examples:    []string{"ohya cloud enroll --account acct-1 --email dev@example.com --endpoint https://cloud.ohya.example --json"},
}

func runCloudEnroll(args []string, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	c := newCommandFlags(cloudEnrollSpec)
	endpoint := c.fs.String("endpoint", "", cloudEndpointUsage)
	account := c.fs.String("account", "", "account `id`")
	email := c.fs.String("email", "", "billing `email`")
	plan := c.fs.String("plan", "standard_monthly", "plan `id`")
	region := c.fs.String("region", "", "region `id`")
	db := c.fs.String("db", filepath.Join(home, ".ohya", "hub.db"), "local hub database `path`")
	tokenEnv := c.fs.String("token-env", "OHYA_CLOUD_TOKEN", "environment `variable` holding the owner token of the hub of the account, if it has one")
	asJSON := c.fs.Bool("json", false, "print one JSON object")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *account == "" {
		return c.usageErrorf("--account is required")
	}
	ep, err := cloudEndpointFlag(c, *endpoint)
	if err != nil {
		return err
	}
	cl, err := cloudclient.New(ep)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudEnrollSpec.name, err)
	}
	est, err := cl.Estimate(context.Background(), *db, *plan)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudEnrollSpec.name, err)
	}
	res, err := cl.CreateEnrollment(context.Background(), cloudclient.EnrollmentRequest{
		AccountID:  *account,
		Email:      *email,
		Plan:       *plan,
		Region:     *region,
		LocalBytes: est.LocalBytes,
	}, strings.TrimSpace(os.Getenv(*tokenEnv)))
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudEnrollSpec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, cloudEnrollSpec.name, res)
	}
	fmt.Fprintf(stdout, "enrollment_id=%s status=%s checkout_url=%s\n", res.EnrollmentID, res.Status, res.CheckoutURL)
	return nil
}

var cloudPollSpec = commandSpec{
	name:        "ohya cloud poll",
	synopsis:    "poll an enrollment status",
	usageLine:   "ohya cloud poll [flags]",
	description: "Polls pending enrollment progress using the poll token stored in --token-env. The first poll after the hub is ready returns the owner token once, in the JSON output only.",
	examples:    []string{"ohya cloud poll --id enr-1 --token-env OHYA_CLOUD_TOKEN --endpoint https://cloud.ohya.example --json"},
}

func runCloudPoll(args []string, stdout, stderr io.Writer) error {
	c := newCommandFlags(cloudPollSpec)
	endpoint := c.fs.String("endpoint", "", cloudEndpointUsage)
	id := c.fs.String("id", "", "enrollment `id`")
	tokenEnv := c.fs.String("token-env", "OHYA_CLOUD_TOKEN", "environment `variable` holding the poll token")
	asJSON := c.fs.Bool("json", false, "print one JSON object")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *id == "" {
		return c.usageErrorf("--id is required")
	}
	tok := strings.TrimSpace(os.Getenv(*tokenEnv))
	if tok == "" {
		return c.usageErrorf("token env var %s is empty", *tokenEnv)
	}
	ep, err := cloudEndpointFlag(c, *endpoint)
	if err != nil {
		return err
	}
	cl, err := cloudclient.New(ep)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudPollSpec.name, err)
	}
	st, err := cl.PollEnrollment(context.Background(), *id, tok)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudPollSpec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, cloudPollSpec.name, st)
	}
	fmt.Fprintf(stdout, "enrollment_id=%s status=%s hub_id=%s generation=%d\n", st.EnrollmentID, st.Status, st.HubID, st.Generation)
	return nil
}

var cloudStatusSpec = commandSpec{
	name:        "ohya cloud status",
	synopsis:    "show managed hub status and backup lag",
	usageLine:   "ohya cloud status [flags]",
	description: "Fetches managed hub quota, state, subscription status, and off-site backup lag.",
	examples:    []string{"ohya cloud status --hub <hub-id> --token-env OHYA_CLOUD_TOKEN --endpoint https://cloud.ohya.example --json"},
}

func runCloudStatus(args []string, stdout, stderr io.Writer) error {
	c := newCommandFlags(cloudStatusSpec)
	endpoint := c.fs.String("endpoint", "", cloudEndpointUsage)
	hubID := c.fs.String("hub", "", "managed hub `id`")
	tokenEnv := c.fs.String("token-env", "OHYA_CLOUD_TOKEN", "environment `variable` holding the bearer token")
	asJSON := c.fs.Bool("json", false, "print one JSON object")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *hubID == "" {
		return c.usageErrorf("--hub is required")
	}
	tok := strings.TrimSpace(os.Getenv(*tokenEnv))
	if tok == "" {
		return c.usageErrorf("token env var %s is empty", *tokenEnv)
	}
	ep, err := cloudEndpointFlag(c, *endpoint)
	if err != nil {
		return err
	}
	cl, err := cloudclient.New(ep)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudStatusSpec.name, err)
	}
	st, err := cl.HubStatus(context.Background(), *hubID, tok)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudStatusSpec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, cloudStatusSpec.name, st)
	}
	fmt.Fprintf(stdout, "hub_id=%v state=%v generation=%v backup_lag_seconds=%v\n",
		st["hub_id"], st["state"], st["generation"], st["backup_lag_seconds"])
	return nil
}

var cloudExportSpec = commandSpec{
	name:        "ohya cloud export",
	synopsis:    "export a managed hub back to self-hosting",
	usageLine:   "ohya cloud export [flags]",
	description: "Downloads a verified standalone hub archive (hub.db, registry.db, manifest, SHA256SUMS) and validates SQLite integrity.",
	examples:    []string{"ohya cloud export --hub <hub-id> --out ~/.ohya-export --token-env OHYA_CLOUD_TOKEN --endpoint https://cloud.ohya.example"},
}

func runCloudExport(args []string, stdout, stderr io.Writer) error {
	c := newCommandFlags(cloudExportSpec)
	endpoint := c.fs.String("endpoint", "", cloudEndpointUsage)
	hubID := c.fs.String("hub", "", "managed hub `id`")
	outDir := c.fs.String("out", "", "destination `directory`")
	tokenEnv := c.fs.String("token-env", "OHYA_CLOUD_TOKEN", "environment `variable` holding the bearer token")
	asJSON := c.fs.Bool("json", false, "print one JSON object")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 {
		return c.usageErrorf("unexpected argument %q", c.fs.Arg(0))
	}
	if *hubID == "" || *outDir == "" {
		return c.usageErrorf("--hub and --out are required")
	}
	tok := strings.TrimSpace(os.Getenv(*tokenEnv))
	if tok == "" {
		return c.usageErrorf("token env var %s is empty", *tokenEnv)
	}
	ep, err := cloudEndpointFlag(c, *endpoint)
	if err != nil {
		return err
	}
	cl, err := cloudclient.New(ep)
	if err != nil {
		return jsonFailurePrint(*asJSON, stdout, cloudExportSpec.name, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	exp, err := cl.ExportAndVerify(ctx, *hubID, tok, *outDir)
	if err != nil {
		err = interruptFailure(err, stderr, "run the export again; the output directory stays unchanged")
		return jsonFailurePrint(*asJSON, stdout, cloudExportSpec.name, err)
	}
	if *asJSON {
		return printJSON(stdout, cloudExportSpec.name, exp)
	}
	fmt.Fprintf(stdout, "exported hub=%s generation=%d sha256=%s to %s\n", exp.HubID, exp.Generation, exp.SHA256, exp.OutDir)
	return nil
}

func runCloudReplica(args []string, stdout, stderr io.Writer) error {
	spec := commandSpec{name: "ohya cloud replica", synopsis: "enroll and sync a local replica", usageLine: "ohya cloud replica --hub ID [flags]", description: "Requests a read-only replica token on first use. Later runs reuse the local token. Set OHYA_CLOUD_URL and OHYA_CLOUD_TOKEN for enrollment."}
	c := newCommandFlags(spec)
	endpoint := c.fs.String("endpoint", "", cloudEndpointUsage)
	hub := c.fs.String("hub", "", "managed hub `id`")
	env := c.fs.String("token-env", "OHYA_CLOUD_TOKEN", "environment variable holding the cloud token")
	state := c.fs.String("state", "", "replica state directory (defaults to ~/.ohya/replica)")
	asJSON := c.fs.Bool("json", false, "print one JSON object")
	if err := c.parse(args, stdout); err != nil {
		return err
	}
	if c.fs.NArg() != 0 || *hub == "" {
		return c.usageErrorf("specify --hub and no positional arguments")
	}
	ep, err := cloudEndpointFlag(c, *endpoint)
	if err != nil {
		return err
	}
	client, err := cloudclient.New(ep)
	if err != nil {
		return c.usageErrorf("invalid cloud endpoint")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := defaultReplicaDir(home, *state)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := replica.ConnectCloud(ctx, dir, client, *hub, strings.TrimSpace(os.Getenv(*env))); err != nil {
		return jsonFailurePrint(*asJSON, stdout, spec.name, err)
	}
	return syncReplica(ctx, dir, spec.name, *asJSON, stdout, stderr)
}
