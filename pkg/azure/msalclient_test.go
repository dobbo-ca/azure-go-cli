package azure

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
)

func TestLoginCommand(t *testing.T) {
	// Matches azure-cli's _generate_login_command.
	got := loginCommand("t1", []string{"s1", "s2"}, "{}")
	want := "az logout\naz login --tenant \"t1\" --scope \"s1\" \"s2\" --claims-challenge \"e30=\""
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := loginCommand("", nil, ""); got != "az logout\naz login" {
		t.Errorf("bare: got %q", got)
	}
}

func TestLoginRequired_NetworkErrorPassesThrough(t *testing.T) {
	netErr := &url.Error{Op: "Post", URL: "https://login.microsoftonline.com", Err: errors.New("connection refused")}
	var loginErr *LoginRequiredError
	if errors.As(loginRequired(netErr, "t", nil, ""), &loginErr) {
		t.Error("a network error got the az login hint")
	}
	if !errors.As(loginRequired(errors.New("no token found"), "t", nil, ""), &loginErr) {
		t.Error("a cache miss did not get the az login hint")
	}
}

func TestBrokerClaims(t *testing.T) {
	t.Setenv("COPILOT_AGENT_SESSION_ID", "")
	if got, _ := brokerClaims("", true); got != `{"access_token":{"xms_cc":{"values":["CP1"]}}}` {
		t.Errorf("default: got %s", got)
	}

	t.Setenv("COPILOT_AGENT_SESSION_ID", "sid-1")
	got, err := brokerClaims(`{"access_token":{"nbf":{"essential":true}},"id_token":{"x":1}}`, true)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"access_token":{"nbf":{"essential":true},"xms_cc":{"values":["CP1"]},"xms_cli_sid":{"values":["sid-1"]}},"id_token":{"x":1}}`
	if got != want {
		t.Errorf("merged: got %s, want %s", got, want)
	}
	if got, _ := brokerClaims("", false); strings.Contains(got, "xms_cli_sid") {
		t.Errorf("non-agentic request got the agentic claim: %s", got)
	}

	t.Setenv("AZURE_IDENTITY_DISABLE_CP1", "1")
	t.Setenv("COPILOT_AGENT_SESSION_ID", "")
	if got, _ := brokerClaims("", true); got != "" {
		t.Errorf("CP1 disabled, no session: got %q, want none", got)
	}
}

func TestWithAgenticSession(t *testing.T) {
	t.Setenv("COPILOT_AGENT_SESSION_ID", "")
	in := map[string]string{"token_type": "ssh-cert"}
	if got := withAgenticSession(in); !reflect.DeepEqual(got, in) {
		t.Errorf("no session: got %v", got)
	}
	t.Setenv("COPILOT_AGENT_SESSION_ID", "sid-1")
	got := withAgenticSession(in)
	if got["client_session"] != "sid-1" || got["token_type"] != "ssh-cert" {
		t.Errorf("got %v", got)
	}
	if _, ok := in["client_session"]; ok {
		t.Error("withAgenticSession changed its input")
	}
}

// Outside az login, the base credential uses the saved record's account
// (not the cache's first), honours the requested scopes, and asks for
// az login instead of opening a browser.
func TestMSALInteractiveCredential_SavedAccountSilentOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AZ_SESSION", "")
	const otherHomeID = "00000000-0000-0000-0000-0000000000bb.d4cc8940-0000-0000-0000-000000000000"
	twoAccounts := `{
		"Account": {
			"a": {"home_account_id": "` + otherHomeID + `", "environment": "login.microsoftonline.com", "realm": "organizations", "local_account_id": "00000000-0000-0000-0000-0000000000bb", "username": "other@example.com", "authority_type": "MSSTS"},
			"b": {"home_account_id": "` + testHomeID + `", "environment": "login.microsoftonline.com", "realm": "organizations", "local_account_id": "00000000-0000-0000-0000-0000000000aa", "username": "user@example.com", "authority_type": "MSSTS"}
		},
		"RefreshToken": {
			"r1": {"home_account_id": "` + otherHomeID + `", "environment": "login.microsoftonline.com", "credential_type": "RefreshToken", "client_id": "04b07795-8ddb-461a-bbee-02f9e1bf7b46", "secret": "other-rt", "family_id": "1"},
			"r2": {"home_account_id": "` + testHomeID + `", "environment": "login.microsoftonline.com", "credential_type": "RefreshToken", "client_id": "04b07795-8ddb-461a-bbee-02f9e1bf7b46", "secret": "user-rt", "family_id": "1"}
		},
		"AppMetadata": {"m": {"environment": "login.microsoftonline.com", "client_id": "04b07795-8ddb-461a-bbee-02f9e1bf7b46", "family_id": "1"}}
	}`
	rec := testRecord
	rec.Version = "1.0" // azidentity rejects a record without it
	if err := config.Save(&config.Profile{AuthenticationRecord: &rec}); err != nil {
		t.Fatal(err)
	}
	var reqs []tokenRequest
	client, err := public.New("04b07795-8ddb-461a-bbee-02f9e1bf7b46",
		public.WithAuthority("https://login.microsoftonline.com/organizations"),
		public.WithCache(&memCache{data: []byte(twoAccounts)}),
		public.WithHTTPClient(fakeAAD{body: revokedGrantBody, reqs: &reqs}),
		public.WithInstanceDiscovery(false),
	)
	if err != nil {
		t.Fatal(err)
	}
	cred := &MSALInteractiveCredential{client: client, scopes: []string{"https://management.azure.com/.default"}}

	_, err = cred.GetToken(context.Background(), policy.TokenRequestOptions{Scopes: []string{"https://graph.microsoft.com/.default"}})
	var loginErr *LoginRequiredError
	if !errors.As(err, &loginErr) {
		t.Fatalf("want *LoginRequiredError, got %T: %v", err, err)
	}
	if len(reqs) != 1 {
		t.Fatalf("want 1 token request, got %d", len(reqs))
	}
	if rt := reqs[0].form.Get("refresh_token"); rt != "user-rt" {
		t.Errorf("redeemed refresh token %q, want the saved account's user-rt", rt)
	}
	if scope := reqs[0].form.Get("scope"); !strings.Contains(scope, "https://graph.microsoft.com/.default") {
		t.Errorf("scope %q ignores the requested scope", scope)
	}

	// An account that isn't in the cache asks for az login.
	rec.HomeAccountID = "missing.missing"
	if err := config.Save(&config.Profile{AuthenticationRecord: &rec}); err != nil {
		t.Fatal(err)
	}
	cred = &MSALInteractiveCredential{client: client}
	if _, err := cred.GetToken(context.Background(), policy.TokenRequestOptions{}); err == nil || !strings.Contains(err.Error(), "az login") {
		t.Errorf("missing account: got %v", err)
	}
}

func TestFindSubscription(t *testing.T) {
	subs := []config.Subscription{
		{ID: "AAAA-1", Name: "Prod", TenantID: "t1"},
		{ID: "bbbb-2", Name: "Dev", TenantID: "t2", IsDefault: true},
		{ID: "cccc-3", Name: "dup", TenantID: "t3"},
		{ID: "dddd-4", Name: "DUP", TenantID: "t4"},
	}
	for _, tc := range []struct{ in, wantTenant, wantErr string }{
		{"", "t2", ""},
		{"aaaa-1", "t1", ""},
		{"prod", "t1", ""},
		{"nope", "", "Subscription 'nope' not found. Check the spelling and casing and try again."},
		{"dup", "", "Multiple subscriptions with the name 'dup' found. Specify the subscription ID."},
	} {
		got, err := findSubscription(subs, tc.in)
		if tc.wantErr != "" {
			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("%q: err = %v, want %q", tc.in, err, tc.wantErr)
			}
			continue
		}
		if err != nil || got.TenantID != tc.wantTenant {
			t.Errorf("%q: got %+v, %v; want tenant %s", tc.in, got, err, tc.wantTenant)
		}
	}
	if _, err := findSubscription(subs[:1], ""); err == nil || !strings.Contains(err.Error(), "az account set") {
		t.Errorf("no default: got %v", err)
	}
}
