package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
)

const (
	idTenant = "72f988bf-86f1-41af-91ab-2d7cd011db47"
	idApp    = "11111111-2222-3333-4444-555555555555"
)

type staticCred struct {
	token string
	err   error
}

func (c staticCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: c.token, ExpiresOn: time.Now().Add(time.Hour)}, c.err
}

// identityEnv isolates the config dir, fakes the credentials and the ARM
// subscription list, and captures stdout.
func identityEnv(t *testing.T, cred staticCred, subs []config.Subscription) (dir string, stdout func() string) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("AZURE_CONFIG_DIR", dir)
	t.Setenv("AZ_SESSION", "")
	oldSP, oldMI, oldDisc := newSPCredential, newMICredential, discoverTenantSubs
	t.Cleanup(func() { newSPCredential, newMICredential, discoverTenantSubs = oldSP, oldMI, oldDisc })
	newSPCredential = func(azure.ServicePrincipalEntry) (azcore.TokenCredential, error) { return cred, nil }
	newMICredential = func(string) (azcore.TokenCredential, error) { return cred, nil }
	discoverTenantSubs = func(_ context.Context, tenant string, _ azcore.TokenCredential) ([]config.Subscription, error) {
		return subs, nil
	}
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = old })
	return dir, func() string {
		w.Close()
		os.Stdout = old
		b, _ := io.ReadAll(r)
		return string(b)
	}
}

func testSubs() []config.Subscription {
	return []config.Subscription{
		{ID: "aaaaaaaa-0000-0000-0000-000000000001", Name: "Dev", State: "Disabled", TenantID: idTenant, EnvironmentName: "AzureCloud"},
		{ID: "aaaaaaaa-0000-0000-0000-000000000002", Name: "Prod", State: "Enabled", TenantID: idTenant, EnvironmentName: "AzureCloud"},
	}
}

func TestCheckLoginArgs(t *testing.T) {
	cases := []struct {
		o    LoginOptions
		want string
	}{
		{LoginOptions{Identity: true, Tenant: "t"}, "usage error: '--identity' is not applicable with other arguments"},
		{LoginOptions{Identity: true, Username: "x"}, "Passing the managed identity ID with --username is no longer supported. Use --client-id, --object-id or --resource-id instead."},
		{LoginOptions{ServicePrincipal: true, Username: "x", UseDeviceCode: true}, "usage error: '--use-device-code' is not applicable with other arguments"},
		{LoginOptions{UseCertSNIssuer: true}, "usage error: '--use-sn-issuer' is only applicable with a service principal"},
		{LoginOptions{ServicePrincipal: true}, "usage error: --service-principal --username NAME --password SECRET --tenant TENANT"},
		{LoginOptions{Username: "x"}, "usage error: --username needs --service-principal"},
		{LoginOptions{Identity: true, UseAzureCLI: true}, "usage error: '--use-azure-cli' is not applicable"},
		{LoginOptions{ServicePrincipal: true, Username: "x", Password: "p"}, ""},
		{LoginOptions{Identity: true, ClientID: "c"}, ""},
	}
	for _, c := range cases {
		err := checkLoginArgs(c.o)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.HasPrefix(err.Error(), c.want)) {
			t.Errorf("%+v: err = %v, want %q", c.o, err, c.want)
		}
	}
}

func TestLoginServicePrincipal(t *testing.T) {
	dir, stdout := identityEnv(t, staticCred{token: "tok"}, testSubs())
	err := Login(context.Background(), LoginOptions{ServicePrincipal: true, Username: idApp, Password: "s3cret", Tenant: idTenant})
	out := stdout()
	if err != nil {
		t.Fatal(err)
	}
	p, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if p.AuthenticationRecord != nil || len(p.Subscriptions) != 2 {
		t.Fatalf("profile = %+v", p)
	}
	for _, s := range p.Subscriptions {
		if s.User.Name != idApp || s.User.Type != "servicePrincipal" {
			t.Errorf("user = %+v", s.User)
		}
		// The first Enabled subscription is the default.
		if s.IsDefault != (s.Name == "Prod") {
			t.Errorf("%s isDefault = %v", s.Name, s.IsDefault)
		}
	}
	store := &azure.ServicePrincipalStore{Path: filepath.Join(dir, "service_principal_entries-go.json")}
	e, err := store.Load(idApp, idTenant)
	if err != nil || e.ClientSecret != "s3cret" {
		t.Fatalf("stored entry = %+v, %v", e, err)
	}
	if !strings.Contains(out, `"cloudName": "AzureCloud"`) || strings.Contains(out, "environmentName") || !strings.Contains(out, `"type": "servicePrincipal"`) {
		t.Errorf("output:\n%s", out)
	}

	// Token routing: every later command gets the service principal.
	if _, err := azure.GetCredential(); err != nil {
		t.Fatalf("GetCredential for a service principal profile: %v", err)
	}

	// Logout removes the stored secret and the profile.
	if err := Logout(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(idApp, idTenant); err == nil {
		t.Error("secret survives logout")
	}
}

func TestLoginServicePrincipalFailureKeepsState(t *testing.T) {
	dir, stdout := identityEnv(t, staticCred{err: errors.New("AADSTS7000215: Invalid client secret provided.")}, testSubs())
	err := Login(context.Background(), LoginOptions{ServicePrincipal: true, Username: idApp, Password: "bad", Tenant: idTenant})
	stdout()
	if err == nil || !strings.Contains(err.Error(), "AADSTS7000215") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "service_principal_entries-go.json")); !os.IsNotExist(err) {
		t.Error("secret persisted after a failed token request")
	}
}

func TestLoginServicePrincipalNoSubscriptions(t *testing.T) {
	_, stdout := identityEnv(t, staticCred{token: "tok"}, nil)
	err := Login(context.Background(), LoginOptions{ServicePrincipal: true, Username: idApp, Password: "s", Tenant: idTenant})
	stdout()
	if err == nil || err.Error() != "No subscriptions found for "+idApp+"." {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginServicePrincipalNoSecretNonInteractive(t *testing.T) {
	_, stdout := identityEnv(t, staticCred{token: "tok"}, testSubs())
	old := readPassword
	t.Cleanup(func() { readPassword = old })
	readPassword = func() (string, error) {
		return "", errors.New("Please specify both username and password in non-interactive mode.")
	}
	err := Login(context.Background(), LoginOptions{ServicePrincipal: true, Username: idApp, Tenant: idTenant})
	stdout()
	if err == nil || !strings.Contains(err.Error(), "non-interactive mode") {
		t.Fatalf("err = %v", err)
	}
}

func fakeJWT(tid string) string {
	return "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"tid":"`+tid+`"}`)) + ".s"
}

func TestLoginManagedIdentity(t *testing.T) {
	_, stdout := identityEnv(t, staticCred{token: fakeJWT(idTenant)}, testSubs())
	err := Login(context.Background(), LoginOptions{Identity: true, ClientID: idApp})
	stdout()
	if err != nil {
		t.Fatal(err)
	}
	p, _ := config.Load()
	u := p.Subscriptions[0].User
	if u.Name != "userAssignedIdentity" || u.Type != "servicePrincipal" || u.AssignedIdentityInfo != "MSIClient-"+idApp {
		t.Fatalf("user = %+v", u)
	}
	if p.Subscriptions[0].TenantID != idTenant {
		t.Errorf("tenant = %s", p.Subscriptions[0].TenantID)
	}
	// get-access-token --tenant <other> fails like Python.
	_, err = azure.TenantCredential("00000000-0000-0000-0000-000000000000", azidentity.AuthenticationRecord{})
	if err == nil || !strings.HasPrefix(err.Error(), "For managed identity account, getting access token for non-current tenants is not supported.") {
		t.Errorf("other tenant: %v", err)
	}
	if _, err := azure.TenantCredential(idTenant, azidentity.AuthenticationRecord{}); err != nil {
		t.Errorf("current tenant: %v", err)
	}
}

func TestLoginManagedIdentityNoSubscriptions(t *testing.T) {
	_, stdout := identityEnv(t, staticCred{token: fakeJWT(idTenant)}, nil)
	err := Login(context.Background(), LoginOptions{Identity: true})
	if err == nil || !strings.HasPrefix(err.Error(), "No access was configured for the managed identity") {
		stdout()
		t.Fatalf("err = %v", err)
	}
	err = Login(context.Background(), LoginOptions{Identity: true, AllowNoSubscriptions: true})
	stdout()
	if err != nil {
		t.Fatal(err)
	}
	p, _ := config.Load()
	s := p.Subscriptions[0]
	if s.Name != tenantLevelAccountName || s.ID != idTenant || s.User.Name != "systemAssignedIdentity" || s.User.AssignedIdentityInfo != "MSI" {
		t.Fatalf("tenant level account = %+v", s)
	}
}
