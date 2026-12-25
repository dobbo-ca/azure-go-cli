package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
	"github.com/cdobbyn/azure-go-cli/pkg/logger"
	"github.com/google/uuid"
	"github.com/manifoldco/promptui"
	"golang.org/x/term"
)

const subscriptionThreshold = 10

// tenantLevelAccountName is the name Python azure-cli gives the account it
// makes for a tenant with no subscriptions (_TENANT_LEVEL_ACCOUNT_NAME).
const tenantLevelAccountName = "N/A(tenant level account)"

// cloudShellLoginWarning is Python azure-cli's _CLOUD_CONSOLE_LOGIN_WARNING.
const cloudShellLoginWarning = "Cloud Shell is automatically authenticated under the initial account signed-in with." +
	" Run 'az login' only if you need to use a different account"

// authorityHost is the Microsoft Entra endpoint used to resolve a tenant
// domain to its ID. Tests point it at a local server.
var authorityHost = "https://login.microsoftonline.com"

// canShowSelector reports whether the pickers can run: Python only shows its
// subscription selector when both stdin and stdout are terminals.
var canShowSelector = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// LoginOptions are the az login flags.
type LoginOptions struct {
	ForceTenantSelection bool
	Subscription         string
	Tenant               string
	UseAzureCLI          bool
	UseDeviceCode        bool
	BrokerMode           string
	// Scopes are sent in the sign-in request (--scope).
	Scopes []string
	// ClaimsChallenge is the base64-encoded claims challenge (--claims-challenge).
	ClaimsChallenge           string
	SkipSubscriptionDiscovery bool
	AllowNoSubscriptions      bool

	// Service principal (--service-principal): Username is the app ID,
	// Password the client secret.
	ServicePrincipal bool
	Username         string
	Password         string
	Certificate      string
	UseCertSNIssuer  bool
	FederatedToken   string

	// Managed identity (--identity), with at most one of the IDs.
	Identity   bool
	ClientID   string
	ObjectID   string
	ResourceID string

	// Output prints a service principal or managed identity login's
	// account list honouring -o and --query; nil prints JSON to stdout.
	Output func(any) error
}

func Login(ctx context.Context, o LoginOptions) error {
	if err := checkLoginArgs(o); err != nil {
		return err
	}
	if o.SkipSubscriptionDiscovery && o.Tenant == "" {
		return fmt.Errorf("usage error: '--skip-subscription-discovery' requires '--tenant'")
	}
	if o.SkipSubscriptionDiscovery && o.Subscription != "" && !isGUID(o.Subscription) {
		return fmt.Errorf("usage error: '--subscription' must be a subscription ID (GUID), not a name, " +
			"when combined with '--skip-subscription-discovery'.")
	}
	claims := ""
	if o.ClaimsChallenge != "" {
		decoded, err := base64.StdEncoding.DecodeString(o.ClaimsChallenge)
		if err != nil {
			return fmt.Errorf("invalid --claims-challenge: %w", err)
		}
		claims = string(decoded)
	}

	tenant := o.Tenant
	if tenant != "" {
		resolved, err := resolveTenant(ctx, azure.HTTPClient, tenant)
		if err != nil {
			return err
		}
		tenant = resolved
	}

	if o.ServicePrincipal || o.Identity {
		return loginIdentity(ctx, o, tenant)
	}

	if os.Getenv("ACC_CLOUD") != "" {
		logger.Warning(cloudShellLoginWarning)
	}

	useDeviceCode := o.UseDeviceCode
	brokerMode := o.BrokerMode
	// The device code flow signs in without the WAM broker.
	if useDeviceCode {
		if brokerMode == BrokerAlways {
			return fmt.Errorf("--broker always cannot be combined with --use-device-code")
		}
		brokerMode = BrokerNever
	}

	// Pick the sign-in mode before touching the profile, so a --broker always
	// failure leaves the existing login intact.
	setAuthMode, err := chooseAuthMode(o.UseAzureCLI, brokerMode, azure.StartBroker)
	if err != nil {
		return err
	}
	authMode := setAuthMode
	if authMode == azure.AuthModeDefault {
		authMode = ""
	}

	// Like Python, fall back to the device code flow where no browser can open.
	if authMode == "" && !useDeviceCode && !canLaunchBrowser(runtime.GOOS, os.Getenv) {
		logger.Debug("No web browser is available. Fall back to device code.")
		useDeviceCode = true
	}

	// Remember the default subscription before the profile is cleared, so a
	// login with no picker can keep it (Python's _set_subscriptions).
	previousDefault := previousDefaultSubscription()

	// Clear any existing profile to ensure fresh login
	// This prevents old subscription data from persisting if the new login fails.
	// It removes only this CLI's own files, never the Python Azure CLI's.
	if err := config.Delete(); err != nil {
		// Ignore errors if profile doesn't exist
		_ = err
	}

	azure.SetAuthMode(setAuthMode)
	azure.SetDeviceCode(useDeviceCode)
	azure.SetLoginOptions(azure.LoginOptions{Tenant: tenant, Scopes: o.Scopes, Claims: claims})

	if o.UseAzureCLI {
		logger.Println("Borrowing tokens from the Azure CLI (az). Make sure you are already signed in with 'az login'.")
		logger.Println("")
	} else if authMode == azure.AuthModeBroker {
		logger.Println("Signing in with Windows (WAM broker).")
		logger.Println("")
	} else if !useDeviceCode {
		logger.Println("A web browser has been opened at %s.", azure.LoginAuthorizeURL())
		logger.Println("Please continue the login in the web browser.")
		logger.Println("If no web browser is available or if the web browser fails to open, use device code flow with `az login --use-device-code`.")
		logger.Println("")
	}

	// Sign in ONCE (browser, device code, WAM, or the borrowed Azure CLI
	// session), then find the subscriptions: in every tenant, or with
	// --tenant only in that tenant (Python's find_using_specific_tenant).
	discover := func() ([]azure.TenantInfo, azidentity.AuthenticationRecord, error) {
		cred, err := azure.BaseCredential()
		if err != nil {
			return nil, azidentity.AuthenticationRecord{}, fmt.Errorf("failed to create credential: %w", err)
		}
		authRecord, err := azure.Authenticate(ctx, cred)
		if err != nil {
			return nil, authRecord, err
		}
		infos, err := discoverSubscriptions(ctx, cred, authRecord, tenant, o)
		return infos, authRecord, err
	}
	tenantInfos, authRecord, err := discover()
	if err != nil && authMode == azure.AuthModeBroker && brokerMode != BrokerAlways && ctx.Err() == nil {
		// Any broker failure (unavailable, or a WAM dialog that dies on a
		// broken VDI image) gets one retry in the browser flow, unless
		// --broker always forbids it.
		logger.Debug("Broker sign-in failed, retrying with browser sign-in: %v", err)
		logger.Println("Windows sign-in failed, opening a browser instead.")
		logger.Println("")
		brokerErr := err
		authMode = ""
		azure.SetAuthMode(azure.AuthModeDefault)
		tenantInfos, authRecord, err = discover()
		if err != nil {
			err = fmt.Errorf("%w (Windows sign-in also failed: %v)", err, brokerErr)
		}
	}
	if err != nil {
		return fmt.Errorf("failed to discover subscriptions: %w", err)
	}

	// Separate tenants with subscriptions from MFA-blocked tenants. A tenant
	// with no subscriptions gets a tenant level account with
	// --allow-no-subscriptions, or in bare --skip-subscription-discovery mode.
	bareMode := o.SkipSubscriptionDiscovery && o.Subscription == ""
	activeTenants, mfaTenants, pickable := classifyTenants(tenantInfos, o.AllowNoSubscriptions || bareMode)

	if len(activeTenants) == 0 && o.SkipSubscriptionDiscovery && o.Subscription != "" {
		return fmt.Errorf("The subscription '%s' could not be retrieved for '%s'. "+
			"Ensure the subscription exists and that you have access to it.", o.Subscription, authRecord.Username)
	}
	if len(activeTenants) == 0 && len(mfaTenants) == 0 {
		return fmt.Errorf("no tenants with subscriptions found")
	}

	// Get all subscriptions for counting
	allSubscriptions := azure.GetAllSubscriptions(activeTenants)
	if len(allSubscriptions) == 0 && len(mfaTenants) == 0 {
		return fmt.Errorf("no subscriptions found")
	}

	var selectedSub *config.Subscription
	interactive := canShowSelector()

	// Decide whether to use two-step or flat selection
	useTenantSelection := o.ForceTenantSelection || len(allSubscriptions) > subscriptionThreshold

	// Where no picker offers the MFA tenants, point at them as Python does.
	if len(mfaTenants) > 0 && (o.Subscription != "" || !interactive || o.SkipSubscriptionDiscovery) {
		logger.Warning("If you need to access subscriptions in the following tenants, please use `az login --tenant TENANT_ID`.")
		for _, t := range mfaTenants {
			logger.Warning("%s", azure.TenantIDName(t.TenantID, t.DisplayName))
		}
	}

	if o.Subscription != "" {
		// Non-interactive: --subscription names which subscription to use, so
		// skip the picker unless the name matches more than one (Python).
		matches := matchSubscriptions(allSubscriptions, o.Subscription)
		switch {
		case len(matches) == 1:
			selectedSub = &matches[0]
		case len(matches) > 1 && interactive:
			selectedSub, err = promptForSubscriptionFlatWithMFA(ctx, keepSubscriptions(activeTenants, matches), nil)
			if err != nil {
				return fmt.Errorf("failed to select subscription: %w", err)
			}
		case len(matches) > 1:
			ids := make([]string, len(matches))
			for i, m := range matches {
				ids[i] = m.ID
			}
			return fmt.Errorf("subscription '%s' matches more than one subscription (%s); use the subscription ID", o.Subscription, strings.Join(ids, ", "))
		case o.SkipSubscriptionDiscovery:
			// Only reachable with --allow-no-subscriptions: the tenant level
			// account is all there is.
			logger.Warning("Subscription '%s' not found. Profile has tenant-level account only.", o.Subscription)
			selectedSub = pickDefaultSubscription(allSubscriptions, previousDefault)
		default:
			msg := fmt.Sprintf("subscription '%s' not found among accessible subscriptions", o.Subscription)
			if len(mfaTenants) > 0 {
				msg += "; some tenants require interactive sign-in, run 'az login --tenant <id>' to sign in to them: " + tenantIDNames(mfaTenants)
			}
			return fmt.Errorf("%s", msg)
		}
	} else if !interactive || o.SkipSubscriptionDiscovery {
		// No terminal for a picker (or nothing to pick from): keep the
		// previous default if it is still there, else the first Enabled
		// subscription, as Python does.
		if len(allSubscriptions) == 0 {
			return fmt.Errorf("no subscriptions found; the tenants that have them require interactive sign-in, run 'az login --tenant <id>' for one of: %s", tenantIDNames(mfaTenants))
		}
		selectedSub = pickDefaultSubscription(allSubscriptions, previousDefault)
	} else if useTenantSelection {
		// Two-step: tenant first, then subscription
		logger.Debug("Using two-step selection (tenant then subscription)")
		selectedTenant, err := promptForTenant(pickable)
		if err != nil {
			return fmt.Errorf("failed to select tenant: %w", err)
		}

		// If the selected tenant needs MFA, authenticate interactively
		if selectedTenant.NeedsMFA {
			authedTenant, err := authenticateMFATenant(ctx, selectedTenant)
			if err != nil {
				return fmt.Errorf("failed to authenticate for tenant '%s': %w", selectedTenant.DisplayName, err)
			}
			selectedTenant = authedTenant
			// Add newly discovered subscriptions to allSubscriptions
			allSubscriptions = append(allSubscriptions, selectedTenant.Subscriptions...)
		}

		selectedSub, err = promptForSubscriptionInTenant(selectedTenant)
		if err != nil {
			return fmt.Errorf("failed to select subscription: %w", err)
		}
	} else {
		// Single-step: flat list of all subscriptions + MFA tenants
		logger.Debug("Using flat selection (%d subscriptions <= threshold of %d)", len(allSubscriptions), subscriptionThreshold)
		selectedSub, err = promptForSubscriptionFlatWithMFA(ctx, activeTenants, mfaTenants)
		if err != nil {
			return fmt.Errorf("failed to select subscription: %w", err)
		}
		// Refresh allSubscriptions in case MFA tenant was selected
		allSubscriptions = azure.GetAllSubscriptions(activeTenants)
		// Ensure the selected sub is in the list
		found := false
		for _, s := range allSubscriptions {
			if s.ID == selectedSub.ID {
				found = true
				break
			}
		}
		if !found {
			allSubscriptions = append(allSubscriptions, *selectedSub)
		}
	}

	// Mark the selected subscription as default
	for i := range allSubscriptions {
		allSubscriptions[i].IsDefault = (allSubscriptions[i].ID == selectedSub.ID)
	}

	// Save profile with authentication record and subscriptions
	profile := config.Profile{
		Subscriptions: allSubscriptions,
		AuthMode:      authMode,
	}
	// azure-cli mode has no MSAL authentication record - tokens are borrowed
	// from the Python Azure CLI's own cache on every request instead.
	if !o.UseAzureCLI {
		profile.AuthenticationRecord = &authRecord
	}
	if authMode == azure.AuthModeBroker {
		profile.BrokerAccountID = azure.BrokerAccountID()
	}

	if err := config.Save(&profile); err != nil {
		return fmt.Errorf("failed to save profile: %w", err)
	}

	logger.Println("")
	logger.Println("Tenant: %s", selectedSub.TenantID)
	logger.Println("Subscription: %s (%s)", selectedSub.Name, selectedSub.ID)
	logger.Println("")
	logger.Info("You have successfully logged in")

	return nil
}

// discoverSubscriptions finds the subscriptions after sign-in. Without a
// tenant it searches every tenant. With a tenant it lists only that tenant's
// subscriptions, gets just --subscription with --skip-subscription-discovery,
// or (bare mode) makes no ARM call. A tenant with nothing found is returned
// with no subscriptions.
func discoverSubscriptions(ctx context.Context, cred azcore.TokenCredential, authRecord azidentity.AuthenticationRecord, tenant string, o LoginOptions) ([]azure.TenantInfo, error) {
	if tenant == "" {
		logger.Notice(os.Stderr, "Retrieving tenants and subscriptions for the selection...")
		return azure.DiscoverAllSubscriptions(ctx, cred, authRecord)
	}
	info := azure.TenantInfo{TenantID: tenant}
	if o.SkipSubscriptionDiscovery && o.Subscription == "" {
		return []azure.TenantInfo{info}, nil
	}
	tenantCred, err := azure.TenantCredential(tenant, authRecord)
	if err != nil {
		return nil, fmt.Errorf("failed to create credential for tenant %s: %w", tenant, err)
	}
	if o.SkipSubscriptionDiscovery {
		sub, err := azure.GetSubscription(ctx, tenant, o.Subscription, tenantCred)
		if err != nil {
			logger.Warning("Failed to retrieve subscription %s: %v", o.Subscription, err)
			return []azure.TenantInfo{info}, nil
		}
		info.Subscriptions = []config.Subscription{*sub}
		return []azure.TenantInfo{info}, nil
	}
	logger.Notice(os.Stderr, "Retrieving subscriptions for the selection...")
	subs, err := azure.DiscoverTenantSubscriptions(ctx, tenant, tenantCred)
	if err != nil {
		return nil, err
	}
	info.Subscriptions = subs
	return []azure.TenantInfo{info}, nil
}

// classifyTenants splits discovered tenants into those with subscriptions
// and those that need MFA, plus the tenant picker entries in discovery order.
// With tenantLevel, a tenant with no subscriptions gets a tenant level
// account; those tenants go after all the others, as Python extends its
// subscription list with them, so the default is a real subscription when
// there is one. Without tenantLevel they are dropped.
func classifyTenants(infos []azure.TenantInfo, tenantLevel bool) (active, mfa, pickable []azure.TenantInfo) {
	var bare []azure.TenantInfo
	for _, t := range infos {
		switch {
		case t.NeedsMFA:
			mfa = append(mfa, t)
		case len(t.Subscriptions) > 0:
			active = append(active, t)
		case tenantLevel:
			t.Subscriptions = []config.Subscription{tenantLevelAccount(t.TenantID)}
			bare = append(bare, t)
		default:
			continue
		}
		pickable = append(pickable, t)
	}
	return append(active, bare...), mfa, pickable
}

// tenantLevelAccount is the account Python makes for a tenant with no
// subscriptions (_build_tenant_level_accounts): the tenant ID stands in for
// the subscription ID.
func tenantLevelAccount(tenantID string) config.Subscription {
	return config.Subscription{
		ID:              tenantID,
		Name:            tenantLevelAccountName,
		State:           "Enabled",
		TenantID:        tenantID,
		EnvironmentName: "AzureCloud",
	}
}

// matchSubscriptions returns the subscriptions whose ID or name equals query,
// ignoring case, as Python's az login --subscription does.
func matchSubscriptions(subs []config.Subscription, query string) []config.Subscription {
	if query == "" {
		return nil
	}
	var out []config.Subscription
	for _, s := range subs {
		if strings.EqualFold(s.ID, query) || strings.EqualFold(s.Name, query) {
			out = append(out, s)
		}
	}
	return out
}

// keepSubscriptions returns the tenants cut down to the subscriptions in
// keep, dropping tenants left with none.
func keepSubscriptions(tenants []azure.TenantInfo, keep []config.Subscription) []azure.TenantInfo {
	ids := make(map[string]bool, len(keep))
	for _, s := range keep {
		ids[s.ID] = true
	}
	var out []azure.TenantInfo
	for _, t := range tenants {
		var subs []config.Subscription
		for _, s := range t.Subscriptions {
			if ids[s.ID] {
				subs = append(subs, s)
			}
		}
		if len(subs) > 0 {
			t.Subscriptions = subs
			out = append(out, t)
		}
	}
	return out
}

// pickDefaultSubscription chooses the default when no picker runs: the
// previous default if it is still present, else the first Enabled
// subscription, else the first (Python's _set_subscriptions and
// _pick_working_subscription). subs must not be empty.
func pickDefaultSubscription(subs []config.Subscription, previousID string) *config.Subscription {
	if previousID != "" {
		for i := range subs {
			if strings.EqualFold(subs[i].ID, previousID) {
				return &subs[i]
			}
		}
	}
	for i := range subs {
		if subs[i].State == "Enabled" {
			return &subs[i]
		}
	}
	return &subs[0]
}

// previousDefaultSubscription returns the default subscription ID of the
// saved profile, or "" if there is none.
func previousDefaultSubscription() string {
	profile, err := config.Load()
	if err != nil {
		return ""
	}
	for _, s := range profile.Subscriptions {
		if s.IsDefault {
			return s.ID
		}
	}
	return ""
}

func tenantIDNames(tenants []azure.TenantInfo) string {
	names := make([]string, len(tenants))
	for i, t := range tenants {
		names[i] = azure.TenantIDName(t.TenantID, t.DisplayName)
	}
	return strings.Join(names, ", ")
}

// canLaunchBrowser reports whether az login can open a browser. Like Python
// (can_launch_browser, is_github_codespaces, in_cloud_console) it says no in
// GitHub Codespaces, in Cloud Shell, and on Linux with no display.
func canLaunchBrowser(goos string, getenv func(string) string) bool {
	if getenv("CODESPACES") == "true" || getenv("ACC_CLOUD") != "" {
		return false
	}
	return goos != "linux" || getenv("DISPLAY") != "" || getenv("WAYLAND_DISPLAY") != ""
}

// isGUID reports whether s parses as a UUID, as Python's is_guid does.
func isGUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

// resolveTenant turns a tenant domain into its tenant ID with the OpenID
// configuration document, as Python's validate_tenant does. A GUID is
// returned unchanged.
func resolveTenant(ctx context.Context, client *http.Client, tenant string) (string, error) {
	if isGUID(tenant) {
		return tenant, nil
	}
	url := fmt.Sprintf("%s/%s/v2.0/.well-known/openid-configuration", authorityHost, tenant)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("failed to resolve tenant '%s': %w", tenant, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to resolve tenant '%s': %w", tenant, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to resolve tenant '%s': %w", tenant, err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("failed to resolve tenant '%s'.\n\nError detail: %s", tenant, body)
	}
	// Example issuer: https://login.microsoftonline.com/72f988bf-86f1-41af-91ab-2d7cd011db47/v2.0
	var doc struct {
		Issuer string `json:"issuer"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("failed to resolve tenant '%s': %w", tenant, err)
	}
	parts := strings.Split(doc.Issuer, "/")
	if len(parts) < 4 || parts[3] == "" {
		return "", fmt.Errorf("failed to resolve tenant '%s': unexpected issuer %q", tenant, doc.Issuer)
	}
	logger.Debug("Resolved tenant domain name %s to GUID %s", tenant, parts[3])
	return parts[3], nil
}

func promptForTenant(tenantInfos []azure.TenantInfo) (*azure.TenantInfo, error) {
	logger.Println("")
	logger.Println("[Tenant selection]")
	logger.Println("")

	templates := &promptui.SelectTemplates{
		Label:    "{{ . }}",
		Active:   `{{ if .NeedsMFA }}` + "\U0001F449 \U0001F510 {{ .DisplayName | yellow }} (requires sign-in)" + `{{ else }}` + "\U0001F449 {{ .DisplayName | cyan }} ({{ .Subscriptions | len }} subscriptions)" + `{{ end }}`,
		Inactive: `{{ if .NeedsMFA }}  ` + "\U0001F510 {{ .DisplayName | yellow }} (requires sign-in)" + `{{ else }}  {{ .DisplayName | cyan }} ({{ .Subscriptions | len }} subscriptions){{ end }}`,
		Selected: "\U0001F449 {{ .DisplayName | green }}",
		Details: `{{ if .NeedsMFA }}
--------- Tenant Details ----------
{{ "Name:" | faint }}	{{ .DisplayName }}
{{ "Domain:" | faint }}	{{ .DefaultDomain }}
{{ "ID:" | faint }}	{{ .TenantID }}
{{ "Status:" | faint }}	Requires additional authentication (MFA){{ else }}
--------- Tenant Details ----------
{{ "Name:" | faint }}	{{ .DisplayName }}
{{ "Domain:" | faint }}	{{ .DefaultDomain }}
{{ "ID:" | faint }}	{{ .TenantID }}
{{ "Subscriptions:" | faint }}	{{ .Subscriptions | len }}{{ end }}`,
	}

	// Create display items with proper tenant names
	type tenantDisplay struct {
		azure.TenantInfo
		DisplayName string
	}

	var items []tenantDisplay
	for _, t := range tenantInfos {
		name := t.DisplayName
		if name == "" {
			name = t.DefaultDomain
		}
		if name == "" {
			name = t.TenantID
		}
		items = append(items, tenantDisplay{
			TenantInfo:  t,
			DisplayName: name,
		})
	}

	prompt := promptui.Select{
		Label:     "Select Tenant",
		Items:     items,
		Templates: templates,
		Size:      10,
	}

	idx, err := runSelect(&prompt)
	if err != nil {
		return nil, err
	}

	return &tenantInfos[idx], nil
}

func promptForSubscriptionInTenant(tenant *azure.TenantInfo) (*config.Subscription, error) {
	if len(tenant.Subscriptions) == 0 {
		return nil, fmt.Errorf("no subscriptions found in tenant")
	}

	tenantName := tenant.DisplayName
	if tenantName == "" {
		tenantName = tenant.DefaultDomain
	}
	if tenantName == "" {
		tenantName = tenant.TenantID
	}

	logger.Println("")
	logger.Println("[Subscription selection]")
	logger.Println("Tenant: %s", tenantName)
	logger.Println("")

	templates := &promptui.SelectTemplates{
		Label:    "{{ . }}",
		Active:   "\U0001F449 {{ .Name | cyan }}",
		Inactive: "  {{ .Name }}",
		Selected: "\U0001F449 {{ .Name | green }}",
		Details: `
--------- Subscription Details ----------
{{ "Name:" | faint }}	{{ .Name }}
{{ "ID:" | faint }}	{{ .ID }}
{{ "State:" | faint }}	{{ .State }}
{{ "Tenant:" | faint }}	{{ .TenantID }}`,
	}

	prompt := promptui.Select{
		Label:     "Select Subscription",
		Items:     tenant.Subscriptions,
		Templates: templates,
		Size:      10,
	}

	idx, err := runSelect(&prompt)
	if err != nil {
		return nil, err
	}

	return &tenant.Subscriptions[idx], nil
}

// authenticateMFATenant performs interactive auth for an MFA-blocked tenant and returns updated TenantInfo
func authenticateMFATenant(ctx context.Context, tenant *azure.TenantInfo) (*azure.TenantInfo, error) {
	tenantName := tenant.DisplayName
	if tenantName == "" {
		tenantName = tenant.TenantID
	}

	logger.Println("")
	logger.Println("Tenant '%s' requires additional authentication (MFA).", tenantName)
	if !azure.DeviceCode() {
		logger.Println("Opening browser for authentication...")
		logger.Println("")
	}

	cred, err := azure.AuthenticateForTenant(ctx, tenant.TenantID)
	if err != nil {
		return nil, err
	}

	subs, err := azure.DiscoverTenantSubscriptions(ctx, tenant.TenantID, cred)
	if err != nil {
		return nil, err
	}

	logger.Info("Found %d subscription(s) in tenant '%s'", len(subs), tenantName)

	return &azure.TenantInfo{
		TenantID:      tenant.TenantID,
		DisplayName:   tenant.DisplayName,
		DefaultDomain: tenant.DefaultDomain,
		Subscriptions: subs,
		NeedsMFA:      false,
	}, nil
}

// promptForSubscriptionFlatWithMFA shows a flat subscription list with MFA-blocked tenants at the bottom
func promptForSubscriptionFlatWithMFA(ctx context.Context, activeTenants []azure.TenantInfo, mfaTenants []azure.TenantInfo) (*config.Subscription, error) {
	logger.Println("")
	logger.Println("[Subscription selection]")
	logger.Println("")

	type selectableItem struct {
		Name       string
		ID         string
		State      string
		TenantID   string
		TenantName string
		IsMFA      bool // True for MFA tenant placeholder items
	}

	var items []selectableItem

	// Add regular subscriptions
	for _, tenant := range activeTenants {
		tenantName := tenant.DisplayName
		if tenantName == "" {
			tenantName = tenant.DefaultDomain
		}
		if tenantName == "" {
			tenantName = tenant.TenantID
		}

		for _, sub := range tenant.Subscriptions {
			items = append(items, selectableItem{
				Name:       sub.Name,
				ID:         sub.ID,
				State:      sub.State,
				TenantID:   sub.TenantID,
				TenantName: tenantName,
				IsMFA:      false,
			})
		}
	}

	// Add MFA tenant placeholders
	for _, tenant := range mfaTenants {
		tenantName := tenant.DisplayName
		if tenantName == "" {
			tenantName = tenant.DefaultDomain
		}
		if tenantName == "" {
			tenantName = tenant.TenantID
		}

		items = append(items, selectableItem{
			Name:       tenantName + " (requires sign-in to view subscriptions)",
			ID:         "",
			TenantID:   tenant.TenantID,
			TenantName: tenantName,
			IsMFA:      true,
		})
	}

	templates := &promptui.SelectTemplates{
		Label:    "{{ . }}",
		Active:   `{{ if .IsMFA }}` + "\U0001F449 \U0001F510 {{ .Name | yellow }}" + `{{ else }}` + "\U0001F449 {{ .Name | cyan }} ({{ .TenantName | faint }})" + `{{ end }}`,
		Inactive: `{{ if .IsMFA }}  ` + "\U0001F510 {{ .Name | yellow }}" + `{{ else }}  {{ .Name }} ({{ .TenantName | faint }}){{ end }}`,
		Selected: "\U0001F449 {{ .Name | green }}",
		Details: `{{ if .IsMFA }}
--------- Tenant Details ----------
{{ "Tenant:" | faint }}	{{ .TenantName }}
{{ "Tenant ID:" | faint }}	{{ .TenantID }}
{{ "Status:" | faint }}	Requires additional authentication (MFA)
{{ "Action:" | faint }}	Select to sign in and view subscriptions{{ else }}
--------- Subscription Details ----------
{{ "Name:" | faint }}	{{ .Name }}
{{ "ID:" | faint }}	{{ .ID }}
{{ "State:" | faint }}	{{ .State }}
{{ "Tenant:" | faint }}	{{ .TenantName }}
{{ "Tenant ID:" | faint }}	{{ .TenantID }}{{ end }}`,
	}

	searcher := func(input string, index int) bool {
		item := items[index]
		name := strings.Replace(strings.ToLower(item.Name), " ", "", -1)
		tenant := strings.Replace(strings.ToLower(item.TenantName), " ", "", -1)
		input = strings.Replace(strings.ToLower(input), " ", "", -1)

		return strings.Contains(name, input) || strings.Contains(tenant, input)
	}

	prompt := promptui.Select{
		Label:     "Select Subscription",
		Items:     items,
		Templates: templates,
		Size:      10,
		Searcher:  searcher,
	}

	idx, err := runSelect(&prompt)
	if err != nil {
		return nil, err
	}

	selected := items[idx]

	// If the user selected an MFA tenant, authenticate and re-render the full list
	if selected.IsMFA {
		mfaTenant := findMFATenant(mfaTenants, selected.TenantID)
		if mfaTenant == nil {
			return nil, fmt.Errorf("tenant %s not found", selected.TenantID)
		}

		resolvedTenant, err := authenticateMFATenant(ctx, mfaTenant)
		if err != nil {
			return nil, err
		}

		if len(resolvedTenant.Subscriptions) == 0 {
			return nil, fmt.Errorf("no subscriptions found in tenant '%s' after authentication", selected.TenantName)
		}

		// Move resolved tenant from mfaTenants to activeTenants and re-render full list
		var remainingMFA []azure.TenantInfo
		for _, t := range mfaTenants {
			if t.TenantID != selected.TenantID {
				remainingMFA = append(remainingMFA, t)
			}
		}

		return promptForSubscriptionFlatWithMFA(ctx, append(activeTenants, *resolvedTenant), remainingMFA)
	}

	// Regular subscription selected
	result := config.Subscription{
		ID:              selected.ID,
		Name:            selected.Name,
		State:           selected.State,
		TenantID:        selected.TenantID,
		EnvironmentName: "AzureCloud",
		IsDefault:       false,
	}
	return &result, nil
}

func findMFATenant(mfaTenants []azure.TenantInfo, tenantID string) *azure.TenantInfo {
	for i := range mfaTenants {
		if mfaTenants[i].TenantID == tenantID {
			return &mfaTenants[i]
		}
	}
	return nil
}
