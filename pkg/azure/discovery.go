package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armsubscriptions"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
	"github.com/cdobbyn/azure-go-cli/pkg/logger"
)

// TenantInfo represents a tenant with its subscriptions
type TenantInfo struct {
	TenantID      string
	DisplayName   string
	DefaultDomain string
	Subscriptions []config.Subscription
	NeedsMFA      bool // True if tenant requires interactive auth (e.g., Conditional Access MFA)
}

// Authenticate signs in with the base credential (this opens the browser,
// device code or WAM prompt ONCE) and returns the authentication record.
// Only the azure-cli mode credential has no explicit Authenticate step: it
// borrows an already-authenticated Python Azure CLI session, so the record
// stays zero-value. Every other mode must still authenticate here.
func Authenticate(ctx context.Context, baseCred azcore.TokenCredential) (azidentity.AuthenticationRecord, error) {
	if authCred, ok := baseCred.(interface {
		Authenticate(context.Context) (azidentity.AuthenticationRecord, error)
	}); ok {
		authRecord, err := authCred.Authenticate(ctx)
		if err != nil {
			return azidentity.AuthenticationRecord{}, fmt.Errorf("failed to authenticate: %w", err)
		}
		return authRecord, nil
	}
	if authMode() != AuthModeAzureCLI {
		return azidentity.AuthenticationRecord{}, fmt.Errorf("credential does not support Authenticate method")
	}
	return azidentity.AuthenticationRecord{}, nil
}

// DiscoverAllSubscriptions discovers subscriptions across all tenants after
// Authenticate. This matches the official Azure CLI flow
// (find_using_common_tenant):
// 1. List all tenants (includes home + guest tenants)
// 2. For each tenant, create tenant-specific credential and get subscriptions silently
//
// A tenant whose listing succeeded with no subscriptions is returned with no
// subscriptions and NeedsMFA false, so az login --allow-no-subscriptions can
// make a tenant level account for it.
func DiscoverAllSubscriptions(ctx context.Context, baseCred azcore.TokenCredential, authRecord azidentity.AuthenticationRecord) ([]TenantInfo, error) {
	// Step 1: List ALL tenants using the base credential
	tenantsClient, err := armsubscriptions.NewTenantsClient(baseCred, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create tenants client: %w", err)
	}

	var allTenants []*armsubscriptions.TenantIDDescription
	tenantPager := tenantsClient.NewListPager(nil)
	for tenantPager.More() {
		tenantPage, err := tenantPager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list tenants: %w", err)
		}
		allTenants = append(allTenants, tenantPage.Value...)
	}

	logger.Info("Found %d accessible tenant(s) (including guest tenants)", len(allTenants))

	// Show which tenants were discovered (debug level)
	for _, t := range allTenants {
		displayName := GetStringValue(t.DisplayName)
		if displayName == "" {
			displayName = GetStringValue(t.DefaultDomain)
		}
		if displayName == "" {
			displayName = *t.TenantID
		}
		logger.Debug("  - %s (Tenant ID: %s)", displayName, *t.TenantID)
	}

	// Step 2: For each tenant, create tenant-specific credential and get subscriptions
	// This matches Python CLI: create new credential per tenant with shared cache
	tenantInfos := []TenantInfo{}
	firstTenant := make(map[string]string) // subscription ID -> first tenant that listed it
	var emptyTenants []string

	for _, tenant := range allTenants {
		if tenant.TenantID == nil {
			continue
		}

		tenantID := *tenant.TenantID
		tenantDisplay := GetStringValue(tenant.DisplayName)
		if tenantDisplay == "" {
			tenantDisplay = GetStringValue(tenant.DefaultDomain)
		}
		if tenantDisplay == "" {
			tenantDisplay = tenantID
		}

		logger.Debug("Getting subscriptions for tenant: %s", tenantDisplay)

		// Create a tenant-specific credential
		// This uses the authentication record from initial auth
		tenantCred, err := createTenantCredential(tenantID, authRecord)
		if err != nil {
			logger.Warning("Failed to create credential for tenant '%s' (%s): %v", tenantDisplay, tenantID, err)
			logger.Info("Skipping tenant '%s' - you may not have necessary permissions", tenantDisplay)
			continue
		}

		// Create subscriptions client with tenant-specific credential
		subsClient, err := armsubscriptions.NewClient(tenantCred, nil)
		if err != nil {
			logger.Warning("Failed to create subscriptions client for tenant '%s' (%s): %v", tenantDisplay, tenantID, err)
			continue
		}

		// List subscriptions in this tenant
		var tenantSubs []config.Subscription
		listed := 0
		mfaRequired := false
		listFailed := false
		subsPager := subsClient.NewListPager(nil)
		for subsPager.More() {
			subsPage, err := subsPager.NextPage(ctx)
			if err != nil {
				// Check if interactive sign-in can fix this (MFA AADSTS50076 or
				// expired refresh token AADSTS70043)
				if needsInteractiveAuth(err) {
					logger.Debug("Tenant '%s' needs interactive sign-in - will offer re-auth if selected", tenantDisplay)
					mfaRequired = true
				} else {
					logger.Warning("Failed to list subscriptions for tenant '%s' (%s): %s", tenantDisplay, tenantID, failureReason(err))
					logger.Info("You may not have sufficient permissions in this tenant")
					listFailed = true
				}
				break
			}

			for _, sub := range subsPage.Value {
				if sub.SubscriptionID == nil || sub.DisplayName == nil {
					continue
				}

				subID := *sub.SubscriptionID
				listed++

				// When a subscription can be listed by multiple tenants, only
				// the first appearance is retained (Python warns the same way).
				if first, seen := firstTenant[subID]; seen {
					logger.Warning("Subscription %s '%s' can be accessed from tenants %s(default) and %s. "+
						"To select a specific tenant when accessing this subscription, use 'az login --tenant TENANT_ID'.",
						subID, *sub.DisplayName, first, tenantID)
					continue
				}
				firstTenant[subID] = tenantID

				subscription := config.Subscription{
					ID:              subID,
					Name:            *sub.DisplayName,
					State:           string(*sub.State),
					TenantID:        tenantID, // Use the tenant we're querying from (token tenant)
					EnvironmentName: "AzureCloud",
					IsDefault:       false,
				}

				tenantSubs = append(tenantSubs, subscription)
			}
		}

		if mfaRequired {
			// Include MFA-blocked tenant so the user can choose to authenticate
			tenantInfos = append(tenantInfos, TenantInfo{
				TenantID:      tenantID,
				DisplayName:   tenantDisplay,
				DefaultDomain: GetStringValue(tenant.DefaultDomain),
				NeedsMFA:      true,
			})
		} else if listed > 0 {
			logger.Debug("Found %d subscription(s) in tenant '%s'", len(tenantSubs), tenantDisplay)
			// Subscriptions is empty when all were duplicates; such a tenant
			// still gets a tenant level account with --allow-no-subscriptions.
			tenantInfos = append(tenantInfos, TenantInfo{
				TenantID:      tenantID,
				DisplayName:   tenantDisplay,
				DefaultDomain: GetStringValue(tenant.DefaultDomain),
				Subscriptions: tenantSubs,
			})
		} else if !listFailed {
			logger.Debug("No subscriptions found in tenant '%s'", tenantDisplay)
			emptyTenants = append(emptyTenants, TenantIDName(tenantID, GetStringValue(tenant.DisplayName)))
			tenantInfos = append(tenantInfos, TenantInfo{
				TenantID:      tenantID,
				DisplayName:   tenantDisplay,
				DefaultDomain: GetStringValue(tenant.DefaultDomain),
			})
		}
	}

	if len(emptyTenants) > 0 {
		logger.Warning("The following tenants don't contain accessible subscriptions. " +
			"Use `az login --allow-no-subscriptions` to have tenant level access.")
		for _, t := range emptyTenants {
			logger.Warning("%s", t)
		}
	}

	totalSubs := 0
	for _, ti := range tenantInfos {
		totalSubs += len(ti.Subscriptions)
	}
	logger.Info("Discovery complete: Found %d subscription(s) across %d tenant(s)", totalSubs, len(tenantInfos))

	return tenantInfos, nil
}

// TenantIDName formats a tenant the way Python's discovery warnings do:
// "<id> '<display name>'", or just the ID when it has no display name.
func TenantIDName(tenantID, displayName string) string {
	if displayName == "" {
		return tenantID
	}
	return fmt.Sprintf("%s '%s'", tenantID, displayName)
}

// createTenantCredential creates a tenant-specific credential for silent token acquisition
// This matches Python CLI's approach of creating tenant-specific PublicClientApplication instances
func createTenantCredential(tenantID string, authRecord azidentity.AuthenticationRecord) (azcore.TokenCredential, error) {
	// NO user interaction - uses cached refresh tokens only (or, in azure-cli
	// mode, the Python Azure CLI's own cached token for this tenant)
	return TenantCredential(tenantID, authRecord)
}

// GetAllSubscriptions flattens all subscriptions from all tenants
func GetAllSubscriptions(tenantInfos []TenantInfo) []config.Subscription {
	var allSubs []config.Subscription
	for _, tenant := range tenantInfos {
		allSubs = append(allSubs, tenant.Subscriptions...)
	}
	return allSubs
}

// DiscoverAllSubscriptionsFromCache discovers subscriptions using cached credentials
// This is used for commands like 'account list' that don't need interactive auth
func DiscoverAllSubscriptionsFromCache(ctx context.Context) ([]TenantInfo, error) {
	// Load profile to get auth record
	profile, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("not authenticated. Please run 'az login' first: %w", err)
	}

	if account, ok := identityAccount(profile); ok {
		return discoverIdentitySubscriptions(ctx, account)
	}
	if profile.AuthMode != AuthModeAzureCLI && profile.AuthenticationRecord == nil {
		return nil, fmt.Errorf("no authentication record found. Please run 'az login'")
	}

	// Create base credential for listing tenants (use organizations)
	baseCred, err := BaseCredential()
	if err != nil {
		return nil, fmt.Errorf("failed to create credential: %w", err)
	}
	// Outside az login, never open the broker's sign-in window.
	if b, ok := baseCred.(*BrokerCredential); ok {
		b.interactive = false
	}

	// List ALL tenants
	tenantsClient, err := armsubscriptions.NewTenantsClient(baseCred, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create tenants client: %w", err)
	}

	var allTenants []*armsubscriptions.TenantIDDescription
	tenantPager := tenantsClient.NewListPager(nil)
	for tenantPager.More() {
		tenantPage, err := tenantPager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list tenants: %w", err)
		}
		allTenants = append(allTenants, tenantPage.Value...)
	}

	// For each tenant, get subscriptions using cached credentials
	tenantInfos := []TenantInfo{}
	seenSubscriptions := make(map[string]bool)

	for _, tenant := range allTenants {
		if tenant.TenantID == nil {
			continue
		}

		tenantID := *tenant.TenantID
		tenantDisplay := GetStringValue(tenant.DisplayName)
		if tenantDisplay == "" {
			tenantDisplay = GetStringValue(tenant.DefaultDomain)
		}
		if tenantDisplay == "" {
			tenantDisplay = tenantID
		}

		// Create tenant-specific cached credential (silent - no user interaction)
		var authRecord azidentity.AuthenticationRecord
		if profile.AuthenticationRecord != nil {
			authRecord = *profile.AuthenticationRecord
		}
		tenantCred, err := TenantCredential(tenantID, authRecord)
		if err != nil {
			continue
		}

		// Create subscriptions client
		subsClient, err := armsubscriptions.NewClient(tenantCred, nil)
		if err != nil {
			continue
		}

		// List subscriptions in this tenant
		var tenantSubs []config.Subscription
		subsPager := subsClient.NewListPager(nil)
		for subsPager.More() {
			subsPage, err := subsPager.NextPage(ctx)
			if err != nil {
				break
			}

			for _, sub := range subsPage.Value {
				if sub.SubscriptionID == nil || sub.DisplayName == nil {
					continue
				}

				subID := *sub.SubscriptionID
				if seenSubscriptions[subID] {
					continue
				}
				seenSubscriptions[subID] = true

				subscription := config.Subscription{
					ID:              subID,
					Name:            *sub.DisplayName,
					State:           string(*sub.State),
					TenantID:        tenantID,
					EnvironmentName: "AzureCloud",
					IsDefault:       false,
				}

				tenantSubs = append(tenantSubs, subscription)
			}
		}

		if len(tenantSubs) > 0 {
			tenantInfos = append(tenantInfos, TenantInfo{
				TenantID:      tenantID,
				DisplayName:   tenantDisplay,
				DefaultDomain: GetStringValue(tenant.DefaultDomain),
				Subscriptions: tenantSubs,
			})
		}
	}

	return tenantInfos, nil
}

func needsInteractiveAuth(err error) bool { return NeedsInteractiveAuth(err) }

// failureReason is err without the az login command a LoginRequiredError
// carries: Python's discovery warnings print only the AAD reason.
func failureReason(err error) string {
	var loginErr *LoginRequiredError
	if errors.As(err, &loginErr) {
		return loginErr.Reason()
	}
	return err.Error()
}

// NeedsInteractiveAuth reports whether a silent token acquisition failed for a
// reason that interactive sign-in can fix: an MFA challenge (AADSTS50076,
// 50078, 50079), or a refresh token that expired or was revoked (AADSTS70043
// sign-in frequency, AADSTS50173 password reset, AADSTS700082 inactivity).
// All are resolved by
// re-authenticating the tenant interactively, so the tenant is offered as
// "requires sign-in".
func NeedsInteractiveAuth(err error) bool {
	if err == nil {
		return false
	}
	// A LoginRequiredError alone doesn't decide it: every failed silent
	// request is one (it carries the az login hint), including those a new
	// sign-in can't fix. Its wrapped cause does.
	//
	// The broker reports the same condition as a status rather than an AADSTS code.
	if interactionRequired(err) {
		return true
	}
	// Match specific codes, not every invalid_grant: a disabled or locked
	// account (AADSTS50057, AADSTS50053) is also invalid_grant, and signing in
	// again can't fix it, so discovery must keep warning about it instead.
	errStr := err.Error()
	for _, code := range []string{
		"AADSTS50076",  // MFA required
		"AADSTS50079",  // MFA enrollment required
		"AADSTS50078",  // MFA claim expired
		"AADSTS70043",  // refresh token expired (sign-in frequency)
		"AADSTS700082", // refresh token expired (inactivity)
		"AADSTS50173",  // refresh token revoked (e.g. password reset)
	} {
		if strings.Contains(errStr, code) {
			return true
		}
	}
	return false
}

// AuthenticateForTenant performs interactive browser authentication targeting a specific tenant
// Used when a tenant requires MFA that wasn't satisfied by the initial login
func AuthenticateForTenant(ctx context.Context, tenantID string) (azcore.TokenCredential, error) {
	// A service principal or managed identity never signs in interactively.
	if currentAuthMode == "" {
		if account, ok := savedIdentityAccount(); ok {
			return IdentityCredential(account, tenantID)
		}
	}
	// In azure-cli mode there's no MSAL browser flow to fall back to - MFA is
	// handled by the Python Azure CLI's own login. Retry through the same
	// tenant-scoped Azure CLI credential; if the tenant still needs sign-in,
	// the caller surfaces that error telling the user to `az login --tenant`.
	if authMode() == AuthModeAzureCLI {
		return TenantCredential(tenantID, azidentity.AuthenticationRecord{})
	}

	// In broker mode the broker owns the interactive sign-in, scoped to this
	// tenant so it can satisfy the tenant's MFA policy.
	if authMode() == AuthModeBroker {
		return NewBrokerCredential(tenantID, true)
	}

	authority := fmt.Sprintf("https://login.microsoftonline.com/%s", tenantID)

	cacheAccessor, err := GetSharedMSALCache()
	if err != nil {
		return nil, fmt.Errorf("failed to create cache: %w", err)
	}

	client, err := NewPublicClient(
		"04b07795-8ddb-461a-bbee-02f9e1bf7b46",
		public.WithAuthority(authority),
		public.WithCache(cacheAccessor),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create MSAL client for tenant: %w", err)
	}

	scopes := []string{"https://management.azure.com/.default"}

	// Interactive auth targeting this specific tenant — will trigger MFA
	result, err := acquireInteractive(ctx, client, scopes)
	if err != nil {
		return nil, fmt.Errorf("interactive authentication failed for tenant %s: %w", tenantID, err)
	}

	// Create a silent credential from the now-cached token
	account := result.Account
	authRecord := azidentity.AuthenticationRecord{
		Authority:     account.Environment,
		HomeAccountID: account.HomeAccountID,
		TenantID:      account.Realm,
		Username:      account.PreferredUsername,
		ClientID:      "04b07795-8ddb-461a-bbee-02f9e1bf7b46",
		Version:       "1.0",
	}

	return NewMSALSilentCredential(tenantID, authRecord)
}

// DiscoverTenantSubscriptions lists subscriptions for a single tenant using the provided credential
func DiscoverTenantSubscriptions(ctx context.Context, tenantID string, cred azcore.TokenCredential) ([]config.Subscription, error) {
	subsClient, err := armsubscriptions.NewClient(cred, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create subscriptions client: %w", err)
	}

	var subs []config.Subscription
	pager := subsClient.NewListPager(nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list subscriptions: %w", err)
		}

		for _, sub := range page.Value {
			if sub.SubscriptionID == nil || sub.DisplayName == nil {
				continue
			}

			subs = append(subs, config.Subscription{
				ID:              *sub.SubscriptionID,
				Name:            *sub.DisplayName,
				State:           string(*sub.State),
				TenantID:        tenantID,
				EnvironmentName: "AzureCloud",
				IsDefault:       false,
				// ARM's tenantId is the home tenant (Python's _attach_token_tenant).
				HomeTenantID: GetStringValue(sub.TenantID),
			})
		}
	}

	return subs, nil
}

// GetSubscription gets one subscription by ID with GET /subscriptions/{id},
// without listing all of them. This is the fast path of az login
// --skip-subscription-discovery --subscription (Python's
// find_specific_subscriptions).
func GetSubscription(ctx context.Context, tenantID, subscriptionID string, cred azcore.TokenCredential) (*config.Subscription, error) {
	subsClient, err := armsubscriptions.NewClient(cred, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create subscriptions client: %w", err)
	}
	res, err := subsClient.Get(ctx, subscriptionID, nil)
	if err != nil {
		return nil, err
	}
	sub := &config.Subscription{
		ID:              GetStringValue(res.SubscriptionID),
		Name:            GetStringValue(res.DisplayName),
		TenantID:        tenantID,
		EnvironmentName: "AzureCloud",
		HomeTenantID:    GetStringValue(res.TenantID),
	}
	if res.State != nil {
		sub.State = string(*res.State)
	}
	return sub, nil
}

var aadErrorBody = regexp.MustCompile(`\{\s*"error"`)

// AADError returns Entra's error_description for a failed token request, as
// Python's check_result shows it, or err unchanged when it has none.
// For AADSTS7000215 it adds Python's PASSWORD_CERTIFICATE_WARNING.
func AADError(err error) error {
	desc := aadErrorDescription(err)
	if desc == "" {
		return err
	}
	if strings.HasPrefix(desc, "AADSTS7000215") {
		desc += "\nThe error may be caused by passing a service principal certificate with --password. " +
			"Please note that --password no longer accepts a service principal certificate. " +
			"To pass a service principal certificate, use --certificate instead."
	}
	return errors.New(desc)
}

// aadErrorDescription extracts the error_description from the JSON body that
// MSAL (compact) or azidentity (indented) embeds in a failed token request's
// error text, or "" if there is none.
func aadErrorDescription(err error) string {
	s := err.Error()
	loc := aadErrorBody.FindStringIndex(s)
	if loc == nil {
		return ""
	}
	i := loc[0]
	var body struct {
		Description string `json:"error_description"`
	}
	if json.NewDecoder(strings.NewReader(s[i:])).Decode(&body) != nil {
		return ""
	}
	return body.Description
}
