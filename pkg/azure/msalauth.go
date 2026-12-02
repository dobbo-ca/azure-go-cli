package azure

import (
	"context"
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
	"github.com/cdobbyn/azure-go-cli/pkg/logger"
)

// MSALInteractiveCredential uses MSAL's AcquireTokenInteractive for initial auth
// Then all subsequent operations use AcquireTokenSilent with the shared cache
type MSALInteractiveCredential struct {
	client public.Client
	scopes []string
	// account is the signed-in account: the one Authenticate signed in, else
	// the saved authentication record's (looked up on first use).
	account public.Account
}

// interactiveOpts returns MSAL options for AcquireTokenInteractive, opening
// the sign-in URL in Microsoft Edge on Windows (see browser_windows.go) so
// Conditional Access policies that require a device PRT don't reject the
// token request with AADSTS53003.
func interactiveOpts() []public.AcquireInteractiveOption {
	if interactiveOpenURL == nil {
		return nil
	}
	return []public.AcquireInteractiveOption{public.WithOpenURL(interactiveOpenURL)}
}

// useDeviceCode switches interactive sign-in to the device code flow
// (`az login --use-device-code`), for hosts with no usable browser.
var useDeviceCode bool

// SetDeviceCode makes interactive sign-in use the device code flow instead of
// opening a browser.
func SetDeviceCode(enabled bool) {
	useDeviceCode = enabled
}

// DeviceCode reports whether interactive sign-in uses the device code flow.
func DeviceCode() bool {
	return useDeviceCode
}

// LoginOptions shape the sign-in that az login does (Python azure-cli's
// --tenant, --scope and --claims-challenge).
type LoginOptions struct {
	// Tenant is the tenant ID to sign in to. Empty means "organizations".
	Tenant string
	// Scopes are requested by the sign-in. Empty means the ARM scope.
	Scopes []string
	// Claims is the decoded claims challenge to send with the sign-in.
	Claims string
}

// loginOptions is set by az login before it signs in.
var loginOptions LoginOptions

// SetLoginOptions sets the tenant, scopes and claims of the next sign-in.
func SetLoginOptions(opts LoginOptions) {
	loginOptions = opts
}

// loginTenant returns the tenant segment of the sign-in authority, as
// Python's _get_authority_url does: the requested tenant, else organizations.
func loginTenant() string {
	if loginOptions.Tenant != "" {
		return loginOptions.Tenant
	}
	return "organizations"
}

// LoginAuthorizeURL returns the authorization endpoint of the sign-in
// authority, for the "A web browser has been opened at ..." message.
func LoginAuthorizeURL() string {
	return "https://login.microsoftonline.com/" + loginTenant() + "/oauth2/v2.0/authorize"
}

// loginScopes returns the scopes for the sign-in request: --scope if given,
// else def.
func loginScopes(def []string) []string {
	if len(loginOptions.Scopes) > 0 {
		return loginOptions.Scopes
	}
	return def
}

// acquireInteractive signs the user in through the browser, or through the
// device code flow when SetDeviceCode(true) was called.
func acquireInteractive(ctx context.Context, client public.Client, scopes []string) (public.AuthResult, error) {
	return acquireInteractiveWithClaims(ctx, client, scopes, "")
}

// acquireInteractiveWithClaims is acquireInteractive with a decoded claims
// challenge, which Python passes to both the browser and device code flows.
func acquireInteractiveWithClaims(ctx context.Context, client public.Client, scopes []string, claims string) (public.AuthResult, error) {
	if !useDeviceCode {
		opts := interactiveOpts()
		if claims != "" {
			opts = append(opts, public.WithClaims(claims))
		}
		return client.AcquireTokenInteractive(ctx, scopes, opts...)
	}
	var dcOpts []public.AcquireByDeviceCodeOption
	if claims != "" {
		dcOpts = append(dcOpts, public.WithClaims(claims))
	}
	dc, err := client.AcquireTokenByDeviceCode(ctx, scopes, dcOpts...)
	if err != nil {
		return public.AuthResult{}, err
	}
	logger.Println(dc.Result.Message)
	return dc.AuthenticationResult(ctx)
}

// NewMSALInteractiveCredential creates the base credential for the sign-in
// authority: "organizations", or the tenant given to SetLoginOptions.
func NewMSALInteractiveCredential() (*MSALInteractiveCredential, error) {
	// Create MSAL PublicClientApplication with the sign-in authority.
	// This is the same as Python CLI's initial authentication
	authority := "https://login.microsoftonline.com/" + loginTenant()

	// Get shared cache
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
		return nil, fmt.Errorf("failed to create MSAL client: %w", err)
	}

	return &MSALInteractiveCredential{
		client: client,
		scopes: []string{"https://management.azure.com/.default"},
	}, nil
}

// Authenticate performs interactive browser authentication and returns the auth record
func (m *MSALInteractiveCredential) Authenticate(ctx context.Context) (azidentity.AuthenticationRecord, error) {
	// AcquireTokenInteractive opens browser for user authentication
	// This is equivalent to Python CLI's acquire_token_interactive
	result, err := acquireInteractiveWithClaims(ctx, m.client, loginScopes(m.scopes), loginOptions.Claims)
	if err != nil {
		return azidentity.AuthenticationRecord{}, fmt.Errorf("interactive authentication failed: %w", err)
	}

	// Convert MSAL account to AuthenticationRecord for compatibility
	account := result.Account
	m.account = account
	authRecord := azidentity.AuthenticationRecord{
		Authority:     account.Environment,
		HomeAccountID: account.HomeAccountID,
		TenantID:      account.Realm,
		Username:      account.PreferredUsername,
		ClientID:      "04b07795-8ddb-461a-bbee-02f9e1bf7b46",
		Version:       "1.0", // Required by Azure SDK
	}

	return authRecord, nil
}

// GetToken implements azcore.TokenCredential interface. It is silent only,
// like the Python Azure CLI: outside az login (which calls Authenticate
// first) a failure asks for az login instead of opening a browser.
func (m *MSALInteractiveCredential) GetToken(ctx context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	scopes := opts.Scopes
	if len(scopes) == 0 {
		scopes = m.scopes
	}
	if m.account.HomeAccountID == "" {
		account, err := m.savedAccount(ctx)
		if err != nil {
			return azcore.AccessToken{}, err
		}
		m.account = account
	}

	silentOpts := append([]public.AcquireSilentOption{public.WithSilentAccount(m.account)}, agenticSilentOpts()...)
	if opts.Claims != "" {
		silentOpts = append(silentOpts, public.WithClaims(opts.Claims))
	}
	// Python's hint names the client's authority tenant, "organizations".
	tenantID := "organizations"
	if opts.TenantID != "" {
		tenantID = opts.TenantID
		silentOpts = append(silentOpts, public.WithTenantID(opts.TenantID))
	}
	result, err := m.client.AcquireTokenSilent(ctx, scopes, silentOpts...)
	if err != nil {
		return azcore.AccessToken{}, loginRequired(err, tenantID, scopes, opts.Claims)
	}
	return azcore.AccessToken{
		Token:     result.AccessToken,
		ExpiresOn: result.ExpiresOn,
	}, nil
}

// savedAccount finds the account of the saved authentication record in the
// MSAL cache by home account ID, as the Python Azure CLI's UserCredential
// does by username, so a cache that holds several accounts can't hand out
// another user's token.
func (m *MSALInteractiveCredential) savedAccount(ctx context.Context) (public.Account, error) {
	profile, err := config.Load()
	if err != nil || profile.AuthenticationRecord == nil || profile.AuthenticationRecord.HomeAccountID == "" {
		return public.Account{}, fmt.Errorf("no authentication record found. Please run 'az login'")
	}
	rec := profile.AuthenticationRecord
	accounts, err := m.client.Accounts(ctx)
	if err != nil {
		return public.Account{}, fmt.Errorf("failed to read the MSAL token cache: %w", err)
	}
	for _, a := range accounts {
		if a.HomeAccountID == rec.HomeAccountID {
			return a, nil
		}
	}
	return public.Account{}, fmt.Errorf("user '%s' does not exist in MSAL token cache. Run `az login`", rec.Username)
}
