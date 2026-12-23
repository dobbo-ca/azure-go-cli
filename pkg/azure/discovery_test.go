package azure

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cdobbyn/azure-go-cli/pkg/azure/msalruntime"
)

// The exact error surfaced when a tenant's cached refresh token has expired due
// to Conditional Access sign-in frequency (AADSTS70043). It must be treated as
// "needs interactive re-auth", same as an MFA challenge.
const reportedTokenExpiredErr = `failed to acquire token silently: http call(https://login.microsoftonline.com/00000000-0000-0000-0000-000000000001/oauth2/v2.0/token)(POST) error: reply status code was 400:
{"error":"invalid_grant","error_description":"AADSTS70043: The refresh token has expired or is invalid due to sign-in frequency checks by conditional access. The token was issued on 2026-07-22T05:15:31.6070000Z and the maximum allowed lifetime for this request is 36000. Trace ID: 00000000-0000-0000-0000-000000000003 Correlation ID: 00000000-0000-0000-0000-000000000004 Timestamp: 2026-07-23 04:41:54Z","error_codes":[70043],"timestamp":"2026-07-23 04:41:54Z","trace_id":"00000000-0000-0000-0000-000000000003","correlation_id":"00000000-0000-0000-0000-000000000004","suberror":"token_expired"}`

func TestNeedsInteractiveAuth(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil error", nil, false},
		{"MFA required (AADSTS50076)", errors.New("failed to list: AADSTS50076: due to a configuration change made by your administrator"), true},
		{"refresh token expired (AADSTS70043)", errors.New(reportedTokenExpiredErr), true},
		{"refresh token revoked (AADSTS50173)", errors.New("reply status code was 400:\n" + revokedGrantBody), true},
		{"refresh token inactive (AADSTS700082)", errors.New(`reply status code was 400:\n{"error":"invalid_grant","error_description":"AADSTS700082: The refresh token has expired due to inactivity.","error_codes":[700082]}`), true},
		{"MFA enrollment (AADSTS50079)", errors.New(`reply status code was 400:\n{"error":"interaction_required","error_description":"AADSTS50079: Due to a configuration change made by your administrator, you must enroll in multi-factor authentication.","error_codes":[50079]}`), true},
		{"disabled account (AADSTS50057)", errors.New(`reply status code was 400:\n{"error":"invalid_grant","error_description":"AADSTS50057: The user account is disabled.","error_codes":[50057]}`), false},
		{"wrapped LoginRequiredError for MFA", fmt.Errorf("list: %w", &LoginRequiredError{TenantID: "t", Err: errors.New("AADSTS50076: MFA")}), true},
		{"broker LoginRequiredError", fmt.Errorf("list: %w", &LoginRequiredError{TenantID: "t", Err: &msalruntime.Error{Status: msalruntime.StatusInteractionRequired}}), true},
		{"broker transient error", &LoginRequiredError{TenantID: "t", Err: &msalruntime.Error{Status: msalruntime.StatusTransientError}}, false},
		{"LoginRequiredError for a disabled account", &LoginRequiredError{TenantID: "t", Err: errors.New(`{"error":"invalid_grant","error_description":"AADSTS50057: The user account is disabled.","error_codes":[50057]}`)}, false},
		{"transient AAD error", errors.New(`reply status code was 503:\n{"error":"temporarily_unavailable","error_description":"AADSTS90033: A transient error has occurred."}`), false},
		{"unrelated permission error", errors.New("AADSTS500011: The resource principal was not found in the tenant"), false},
		{"plain network error", errors.New("dial tcp: connection refused"), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := needsInteractiveAuth(tc.err); got != tc.want {
				t.Errorf("needsInteractiveAuth() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFailureReason(t *testing.T) {
	err := fmt.Errorf("list: %w", &LoginRequiredError{TenantID: "t", Scopes: []string{"s"}, Err: errors.New(`reply status code was 400:
{"error":"invalid_grant","error_description":"AADSTS50057: The user account is disabled.","error_codes":[50057]}`)})
	if got := failureReason(err); got != "AADSTS50057: The user account is disabled." {
		t.Errorf("got %q", got)
	}
}
