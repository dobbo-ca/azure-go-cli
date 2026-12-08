package azure

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"strings"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
	"github.com/cdobbyn/azure-go-cli/pkg/azure/msalruntime"
)

// NewPublicClient creates an MSAL public client. Like the Python Azure CLI
// (auth/identity.py), it declares the CP1 client capability, so tokens are
// CAE-enabled and claims challenges can be answered, unless
// AZURE_IDENTITY_DISABLE_CP1 is set.
func NewPublicClient(clientID string, opts ...public.Option) (public.Client, error) {
	if caps := clientCapabilities(); caps != nil {
		opts = append(opts, public.WithClientCapabilities(caps))
	}
	return public.New(clientID, append([]public.Option{public.WithHTTPClient(HTTPClient)}, opts...)...)
}

func clientCapabilities() []string {
	if _, disabled := os.LookupEnv("AZURE_IDENTITY_DISABLE_CP1"); disabled {
		return nil
	}
	return []string{"CP1"}
}

// AgenticSessionID returns COPILOT_AGENT_SESSION_ID, set by an agent
// orchestrator (e.g. Copilot, Azure MCP) that runs the CLI. See the Python
// Azure CLI's auth/agentic_session.py. The broker path sends it as
// client_session plus the xms_cli_sid claim; the MSAL path as the
// client_session token request parameter, with its own access token cache
// partition (see agenticSilentOpts), like Python's two paths.
func AgenticSessionID() string {
	return os.Getenv("COPILOT_AGENT_SESSION_ID")
}

// agenticSilentOpts returns the AcquireTokenSilent options that carry an
// active agentic session: MSAL Go's only hook for extra token request
// parameters is an authentication scheme, whose key ID also partitions the
// access token cache, as Python's client_session does through ext_cache_key.
func agenticSilentOpts() []public.AcquireSilentOption {
	sid := AgenticSessionID()
	if sid == "" {
		return nil
	}
	return []public.AcquireSilentOption{public.WithAuthenticationScheme(agenticScheme{sid: sid})}
}

// agenticScheme is a Bearer scheme that adds client_session to the request.
type agenticScheme struct{ sid string }

func (a agenticScheme) TokenRequestParams() map[string]string {
	return map[string]string{"client_session": a.sid}
}
func (a agenticScheme) KeyID() string                             { return "agentic:" + a.sid }
func (agenticScheme) FormatAccessToken(at string) (string, error) { return at, nil }
func (agenticScheme) AccessTokenType() string                     { return "Bearer" }

// CapabilityClaims returns the claims an MSAL request carries for the CP1
// capability ("" when AZURE_IDENTITY_DISABLE_CP1 is set), for requests built
// by hand rather than through MSAL.
func CapabilityClaims() string {
	c, _ := brokerClaims("", false)
	return c
}

// withAgenticSession returns extra plus client_session when an agentic
// session is active, as azure-cli's UserCredential adds to its request data.
func withAgenticSession(extra map[string]string) map[string]string {
	sid := AgenticSessionID()
	if sid == "" {
		return extra
	}
	out := maps.Clone(extra)
	if out == nil {
		out = map[string]string{}
	}
	out["client_session"] = sid
	return out
}

// mergeAccessTokenClaims merges add into the "access_token" object of the
// claims JSON in existing (which may be empty), as MSAL Python's
// _merge_claims_challenge_and_capabilities and azure-cli's
// merge_access_token_claims do.
func mergeAccessTokenClaims(existing string, add map[string]any) (string, error) {
	claims := map[string]any{}
	if existing != "" {
		if err := json.Unmarshal([]byte(existing), &claims); err != nil {
			return "", fmt.Errorf("invalid claims challenge: %w", err)
		}
	}
	at, _ := claims["access_token"].(map[string]any)
	if at == nil {
		at = map[string]any{}
	}
	for k, v := range add {
		at[k] = v
	}
	claims["access_token"] = at
	b, err := json.Marshal(claims)
	return string(b), err
}

// brokerClaims returns the decoded claims the WAM broker gets: the claims
// challenge plus the CP1 capability (xms_cc), as MSAL Python sends through
// the broker, and, when agentic, the agentic session marker (xms_cli_sid), as
// azure-cli's UserCredential adds to silent requests.
func brokerClaims(challenge string, agentic bool) (string, error) {
	add := map[string]any{}
	if caps := clientCapabilities(); caps != nil {
		add["xms_cc"] = map[string]any{"values": caps}
	}
	if sid := AgenticSessionID(); agentic && sid != "" {
		add["xms_cli_sid"] = map[string]any{"values": []string{sid}}
	}
	if len(add) == 0 {
		return challenge, nil
	}
	return mergeAccessTokenClaims(challenge, add)
}

// loginRequired wraps a failed silent token request in a LoginRequiredError,
// which carries the az login command that fixes it, as the Python Azure CLI's
// aad_error_handler does for every MSAL error. Errors that signing in again
// can't fix pass through: network failures, and AADSTS7000215 (bad client
// secret, which Python answers with a certificate hint instead).
func loginRequired(err error, tenantID string, scopes []string, claims string) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) || hasAADErrorCode(err, 7000215) || errors.Is(err, msalruntime.ErrNotAvailable) {
		return err
	}
	// MSAL Go's cache miss; Python's check_result answers it differently.
	if err.Error() == "no token found" {
		return errNoCachedToken
	}
	return &LoginRequiredError{TenantID: tenantID, Scopes: scopes, Claims: claims, Err: err}
}

var errNoCachedToken = errors.New("Can't find token from MSAL cache.\nTo re-authenticate, please run:\naz login")

// LoginRequiredError is a silent token failure with the az login command
// that fixes it. Like the Python Azure CLI, commands fail with the AAD reason
// and that command instead of opening a browser mid-command. Whether a new
// sign-in fixes it for sure (an MFA challenge, a revoked refresh token) is
// NeedsInteractiveAuth's call.
type LoginRequiredError struct {
	TenantID string
	Scopes   []string
	Claims   string
	Err      error
}

// Reason is the failure without the az login command, which is what
// warnings print, as Python logs str(AuthenticationError).
func (e *LoginRequiredError) Reason() string {
	if desc := aadErrorDescription(e.Err); desc != "" {
		return desc
	}
	return e.Err.Error()
}

func (e *LoginRequiredError) Error() string {
	return e.Reason() + "\nRun the command below to authenticate interactively; additional arguments may be added as needed:\n" + loginCommand(e.TenantID, e.Scopes, e.Claims)
}

func (e *LoginRequiredError) Unwrap() error { return e.Err }

// loginCommand matches the Python Azure CLI's _generate_login_command.
func loginCommand(tenantID string, scopes []string, claims string) string {
	cmd := []string{"az login"}
	if tenantID != "" {
		cmd = append(cmd, "--tenant", `"`+tenantID+`"`)
	}
	if len(scopes) > 0 {
		cmd = append(cmd, "--scope")
		for _, s := range scopes {
			cmd = append(cmd, `"`+s+`"`)
		}
	}
	if claims != "" {
		cmd = append(cmd, "--claims-challenge", `"`+base64.StdEncoding.EncodeToString([]byte(claims))+`"`)
	}
	return "az logout\n" + strings.Join(cmd, " ")
}

// hasAADErrorCode reports whether the AAD error body MSAL embeds in err lists code.
func hasAADErrorCode(err error, code int) bool {
	s := err.Error()
	i := strings.Index(s, `{"error"`)
	if i < 0 {
		return false
	}
	var body struct {
		Codes []int `json:"error_codes"`
	}
	if json.NewDecoder(strings.NewReader(s[i:])).Decode(&body) != nil {
		return false
	}
	for _, c := range body.Codes {
		if c == code {
			return true
		}
	}
	return false
}
