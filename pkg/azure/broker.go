package azure

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/cdobbyn/azure-go-cli/pkg/azure/msalruntime"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
	"github.com/cdobbyn/azure-go-cli/pkg/logger"
)

// AuthModeBroker signs in through the Windows WAM broker (msalruntime.dll),
// which satisfies device-based Conditional Access without a browser. Only
// reachable on Windows, where the DLL is embedded in the binary. See
// StartBroker.
const AuthModeBroker = "broker"

// brokerClientID is the Azure CLI's client ID, as used everywhere else here.
const brokerClientID = "04b07795-8ddb-461a-bbee-02f9e1bf7b46"

// ErrBrokerUnavailable reports that the WAM broker can't serve this machine,
// either because msalruntime.dll is missing or because the broker itself said
// so mid-flight. Callers test for it with errors.Is and fall back to the
// browser flow.
var ErrBrokerUnavailable = msalruntime.ErrNotAvailable

// currentBrokerAccountID is the broker account ID from this process's
// sign-in. Login authenticates before a profile exists to read it from.
var currentBrokerAccountID string

// BrokerAccountID returns the broker account ID for the active sign-in: this
// process's if it just signed in, otherwise the saved profile's.
func BrokerAccountID() string {
	if currentBrokerAccountID != "" {
		return currentBrokerAccountID
	}
	profile, err := config.Load()
	if err != nil {
		return ""
	}
	return profile.BrokerAccountID
}

// StartBroker loads the WAM broker and reports why it can't be used. Failure
// is the normal case (non-Windows, or Windows without msalruntime.dll), so
// it's logged at debug level; az login decides whether that is fatal.
func StartBroker() error {
	if err := msalruntime.Startup(); err != nil {
		logger.Debug("WAM broker unavailable: %v", err)
		return err
	}
	return nil
}

// BrokerCredential acquires tokens through the WAM broker. Silent acquisition
// is tried first; interactive credentials fall back to the broker's sign-in UI
// when the broker reports that interaction is required.
type BrokerCredential struct {
	authority   string
	interactive bool
	accountID   string
}

// NewBrokerCredential creates a broker credential for the given tenant
// ("organizations" for the initial sign-in). Only the credential used for the
// initial sign-in is interactive; tenant-scoped credentials are silent, so
// discovering N tenants can't pop N sign-in windows.
func NewBrokerCredential(tenantID string, interactive bool) (*BrokerCredential, error) {
	if err := msalruntime.Startup(); err != nil {
		return nil, err
	}
	return &BrokerCredential{
		authority:   brokerAuthorityPrefix + tenantID,
		interactive: interactive,
		accountID:   BrokerAccountID(),
	}, nil
}

// Authenticate performs the initial sign-in and returns an authentication
// record. Discovery calls this on the base credential; the broker account ID
// it establishes is what every later silent acquisition keys off.
func (b *BrokerCredential) Authenticate(ctx context.Context) (azidentity.AuthenticationRecord, error) {
	res, err := b.token(ctx, b.authority, loginScopes([]string{"https://management.azure.com/.default"}), loginOptions.Claims)
	if err != nil {
		return azidentity.AuthenticationRecord{}, err
	}
	return azidentity.AuthenticationRecord{
		Authority:     "login.microsoftonline.com",
		HomeAccountID: res.HomeAccountID,
		Username:      usernameFromIDToken(res.IDToken),
		ClientID:      brokerClientID,
		Version:       "1.0",
	}, nil
}

// GetToken implements azcore.TokenCredential. opts.Claims (a CAE claims
// challenge) goes to the broker as decoded claims, and opts.TenantID
// overrides the tenant.
func (b *BrokerCredential) GetToken(ctx context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	scopes := opts.Scopes
	if len(scopes) == 0 {
		scopes = []string{"https://management.azure.com/.default"}
	}
	authority := b.authority
	if opts.TenantID != "" {
		authority = brokerAuthorityPrefix + opts.TenantID
	}
	res, err := b.token(ctx, authority, scopes, opts.Claims)
	if err != nil {
		return azcore.AccessToken{}, err
	}
	return azcore.AccessToken{Token: res.AccessToken, ExpiresOn: res.ExpiresOn}, nil
}

const brokerAuthorityPrefix = "https://login.microsoftonline.com/"

func (b *BrokerCredential) token(ctx context.Context, authority string, scopes []string, challenge string) (*msalruntime.AuthResult, error) {
	if b.accountID != "" {
		// Like azure-cli's UserCredential, a silent request carries the
		// agentic session, if any.
		claims, err := brokerClaims(challenge, true)
		if err != nil {
			return nil, err
		}
		res, err := b.silent(ctx, authority, scopes, claims, withAgenticSession(nil))
		if err == nil {
			return res, nil
		}
		tenantID := strings.TrimPrefix(authority, brokerAuthorityPrefix)
		if !interactionRequired(err) {
			if b.interactive {
				return nil, err
			}
			return nil, loginRequired(err, tenantID, scopes, challenge)
		}
		if !b.interactive {
			return nil, &LoginRequiredError{TenantID: tenantID, Scopes: scopes, Claims: challenge, Err: err}
		}
		logger.Debug("Broker requires interaction for %s: %v", authority, err)
	} else if !b.interactive {
		return nil, fmt.Errorf("no broker account for silent token acquisition. Please run 'az login'")
	}

	claims, err := brokerClaims(challenge, false)
	if err != nil {
		return nil, err
	}
	return b.interactiveSignIn(ctx, authority, scopes, "", claims, nil)
}

func (b *BrokerCredential) interactiveSignIn(ctx context.Context, authority string, scopes []string, loginHint, claims string, extra map[string]string) (*msalruntime.AuthResult, error) {
	res, err := msalruntime.SignInInteractively(ctx, authority, brokerClientID, scopes, 0, loginHint, claims, withMSAPassthrough(extra))
	if err != nil {
		return nil, err
	}
	if res.AccountID != "" {
		b.accountID = res.AccountID
		currentBrokerAccountID = res.AccountID
	}
	return res, nil
}

func (b *BrokerCredential) silent(ctx context.Context, authority string, scopes []string, claims string, extra map[string]string) (*msalruntime.AuthResult, error) {
	account, err := msalruntime.ReadAccountByID(ctx, b.accountID)
	if err != nil {
		return nil, err
	}
	defer account.Close()
	return msalruntime.AcquireTokenSilently(ctx, account, authority, brokerClientID, scopes, claims, extra)
}

// withMSAPassthrough returns extra plus msal_request_type=consumer_passthrough,
// which MSAL Python sends to WAM for azure-cli's enable_msa_passthrough so
// that personal Microsoft accounts can sign in as guests of a tenant. Like
// MSAL Python, only interactive sign-ins send it, and never for an SSH
// certificate (a known PyMsalRuntime issue).
func withMSAPassthrough(extra map[string]string) map[string]string {
	if extra["token_type"] == "ssh-cert" {
		return extra
	}
	out := map[string]string{"msal_request_type": "consumer_passthrough"}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// SSHCertificate gets an Entra ID SSH certificate for the key in reqCnf
// through WAM, the same way MSAL Python does on Windows: silently first,
// then interactively (e.g. for Conditional Access) with the same request.
func (b *BrokerCredential) SSHCertificate(ctx context.Context, scope, reqCnf, keyID string) (string, error) {
	if b.accountID == "" {
		return "", fmt.Errorf("no broker account for silent token acquisition. Please run 'az login'")
	}
	scopes := []string{scope}
	extra := withAgenticSession(map[string]string{
		"token_type": "ssh-cert",
		"req_cnf":    reqCnf,
		"key_id":     keyID,
	})
	claims, err := brokerClaims("", true)
	if err != nil {
		return "", err
	}
	res, err := b.silent(ctx, b.authority, scopes, claims, extra)
	if err != nil && interactionRequired(err) {
		logger.Warning("Interactively acquiring token for scope '%s'. Continue the login in the sign-in window.", scope)
		// Preselect the signed-in user, as azure-cli does with login_hint.
		// Python sends the capabilities but not the agentic claim here.
		if claims, err = brokerClaims("", false); err != nil {
			return "", err
		}
		res, err = b.interactiveSignIn(ctx, b.authority, scopes, config.DefaultUserName(), claims, extra)
	}
	if err != nil {
		return "", err
	}
	// WAM does not report the token type; cert blobs start with AAAA.
	if !strings.HasPrefix(res.AccessToken, "AAAA") {
		return "", fmt.Errorf("broker returned a token that is not an SSH certificate")
	}
	return res.AccessToken, nil
}

// interactionRequired reports whether the broker failed for a reason that
// signing in interactively can fix.
func interactionRequired(err error) bool {
	var brokerErr *msalruntime.Error
	if !errors.As(err, &brokerErr) {
		return false
	}
	switch brokerErr.Status {
	case msalruntime.StatusInteractionRequired, msalruntime.StatusAccountNotFound, msalruntime.StatusAccountUnusable:
		return true
	}
	return false
}

// usernameFromIDToken reads the sign-in name from an ID token, the way MSAL
// fills an account's username: preferred_username, else upn. The token came
// straight from the broker, so its signature is not checked here.
func usernameFromIDToken(idToken string) string {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		PreferredUsername string `json:"preferred_username"`
		UPN               string `json:"upn"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	if claims.PreferredUsername != "" {
		return claims.PreferredUsername
	}
	return claims.UPN
}
