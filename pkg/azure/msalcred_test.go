package azure

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/cache"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
)

const (
	testTenant = "729c6ac2-4fef-4db3-bae0-25ccb8bd9902"
	testHomeID = "00000000-0000-0000-0000-0000000000aa.d4cc8940-0000-0000-0000-000000000000"
)

// revokedGrantBody is the token endpoint reply after a password reset
// revoked the cached refresh token.
const revokedGrantBody = `{"error":"invalid_grant","error_description":"AADSTS50173: The provided grant has expired due to it being revoked, a fresh auth token is needed. The user might have changed or reset their password.","error_codes":[50173]}`

// memCache holds an MSAL cache with one account and its refresh token, and
// no access token, so AcquireTokenSilent must redeem the refresh token.
type memCache struct{ data []byte }

func (m *memCache) Replace(_ context.Context, u cache.Unmarshaler, _ cache.ReplaceHints) error {
	return u.Unmarshal(m.data)
}

func (m *memCache) Export(_ context.Context, c cache.Marshaler, _ cache.ExportHints) error {
	var err error
	m.data, err = c.Marshal()
	return err
}

// fakeAAD answers tenant discovery for any tenant and fails every token
// request with body. If reqs is set, it records each token request.
type fakeAAD struct {
	body string
	reqs *[]tokenRequest
}

type tokenRequest struct {
	tenant string
	form   url.Values
}

func (f fakeAAD) Do(req *http.Request) (*http.Response, error) {
	tenant := strings.Split(strings.TrimPrefix(req.URL.Path, "/"), "/")[0]
	status, body := http.StatusOK, `{"authorization_endpoint":"https://login.microsoftonline.com/`+tenant+`/oauth2/v2.0/authorize","token_endpoint":"https://login.microsoftonline.com/`+tenant+`/oauth2/v2.0/token","issuer":"https://login.microsoftonline.com/`+tenant+`/v2.0"}`
	if strings.HasSuffix(req.URL.Path, "/oauth2/v2.0/token") {
		status, body = http.StatusBadRequest, f.body
		if f.reqs != nil {
			raw, _ := io.ReadAll(req.Body)
			form, _ := url.ParseQuery(string(raw))
			*f.reqs = append(*f.reqs, tokenRequest{tenant: tenant, form: form})
		}
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func (fakeAAD) CloseIdleConnections() {}

// seedCache is an MSAL cache with one account and its refresh token.
const seedCache = `{
	"Account": {"a": {"home_account_id": "` + testHomeID + `", "environment": "login.microsoftonline.com", "realm": "organizations", "local_account_id": "00000000-0000-0000-0000-0000000000aa", "username": "user@example.com", "authority_type": "MSSTS"}},
	"RefreshToken": {"r": {"home_account_id": "` + testHomeID + `", "environment": "login.microsoftonline.com", "credential_type": "RefreshToken", "client_id": "04b07795-8ddb-461a-bbee-02f9e1bf7b46", "secret": "revoked-rt", "family_id": "1"}},
	"AppMetadata": {"m": {"environment": "login.microsoftonline.com", "client_id": "04b07795-8ddb-461a-bbee-02f9e1bf7b46", "family_id": "1"}}
}`

var testRecord = azidentity.AuthenticationRecord{
	Authority:     "login.microsoftonline.com",
	HomeAccountID: testHomeID,
	TenantID:      "organizations",
	Username:      "user@example.com",
}

// silentCred builds an MSALSilentCredential for testTenant over seedCache
// and a fakeAAD that fails token requests with body.
func silentCred(t *testing.T, body string, reqs *[]tokenRequest) *MSALSilentCredential {
	t.Helper()
	cred, err := newMSALSilentCredential(testTenant, testRecord,
		public.WithCache(&memCache{data: []byte(seedCache)}),
		public.WithHTTPClient(fakeAAD{body: body, reqs: reqs}),
		public.WithInstanceDiscovery(false),
	)
	if err != nil {
		t.Fatal(err)
	}
	return cred
}

func TestMSALSilentCredential_RevokedRefreshTokenAsksForLogin(t *testing.T) {
	cred := silentCred(t, revokedGrantBody, nil)

	_, err := cred.GetToken(context.Background(), policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}})
	if err == nil {
		t.Fatal("GetToken succeeded with a revoked refresh token")
	}
	var loginErr *LoginRequiredError
	if !errors.As(err, &loginErr) {
		t.Fatalf("want *LoginRequiredError, got %T: %v", err, err)
	}
	msg := err.Error()
	for _, want := range []string{"AADSTS50173", "Run the command below to authenticate interactively", "az logout\naz login --tenant \"" + testTenant + "\" --scope \"https://management.azure.com/.default\""} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "http call(") {
		t.Errorf("error leaks the raw MSAL HTTP text: %q", msg)
	}
	if !needsInteractiveAuth(err) {
		t.Error("needsInteractiveAuth = false for a revoked refresh token")
	}
}

// Every AAD error gets the az login hint, like Python's aad_error_handler,
// but only those a sign-in surely fixes count as needsInteractiveAuth.
func TestMSALSilentCredential_OtherAADErrorsGetLoginHint(t *testing.T) {
	disabled := `{"error":"invalid_grant","error_description":"AADSTS50057: The user account is disabled.","error_codes":[50057]}`
	_, err := silentCred(t, disabled, nil).GetToken(context.Background(), policy.TokenRequestOptions{})
	var loginErr *LoginRequiredError
	if !errors.As(err, &loginErr) {
		t.Fatalf("want *LoginRequiredError, got %T: %v", err, err)
	}
	if needsInteractiveAuth(err) {
		t.Error("needsInteractiveAuth = true for a disabled account")
	}

	badSecret := `{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided.","error_codes":[7000215]}`
	_, err = silentCred(t, badSecret, nil).GetToken(context.Background(), policy.TokenRequestOptions{})
	if err == nil || errors.As(err, &loginErr) {
		t.Fatalf("AADSTS7000215: want a plain error, got %T: %v", err, err)
	}
}

// The token request declares CP1 (CAE) and carries a claims challenge and a
// tenant override.
func TestMSALSilentCredential_ClaimsCapabilitiesAndTenant(t *testing.T) {
	const other = "11111111-2222-3333-4444-555555555555"
	challenge := `{"access_token":{"nbf":{"essential":true,"value":"1700000000"}}}`
	var reqs []tokenRequest
	_, err := silentCred(t, revokedGrantBody, &reqs).GetToken(context.Background(), policy.TokenRequestOptions{
		Scopes:   []string{"https://storage.azure.com/.default"},
		Claims:   challenge,
		TenantID: other,
	})
	if len(reqs) != 1 {
		t.Fatalf("want 1 token request, got %d (err %v)", len(reqs), err)
	}
	if reqs[0].tenant != other {
		t.Errorf("token request went to tenant %q, want %q", reqs[0].tenant, other)
	}
	claims := reqs[0].form.Get("claims")
	for _, want := range []string{`"nbf"`, `"xms_cc":{"values":["CP1"]}`} {
		if !strings.Contains(claims, want) {
			t.Errorf("claims %q does not contain %s", claims, want)
		}
	}
	var loginErr *LoginRequiredError
	if !errors.As(err, &loginErr) || loginErr.TenantID != other || loginErr.Claims != challenge {
		t.Fatalf("want LoginRequiredError for %s with the challenge, got %v", other, err)
	}
	if !strings.Contains(err.Error(), "--claims-challenge \""+base64.StdEncoding.EncodeToString([]byte(challenge))+"\"") {
		t.Errorf("hint lacks the base64 claims challenge: %v", err)
	}

	t.Setenv("AZURE_IDENTITY_DISABLE_CP1", "")
	reqs = nil
	_, _ = silentCred(t, revokedGrantBody, &reqs).GetToken(context.Background(), policy.TokenRequestOptions{})
	if len(reqs) != 1 || reqs[0].form.Has("claims") {
		t.Errorf("AZURE_IDENTITY_DISABLE_CP1 set: want no claims, got %v", reqs)
	}
}
