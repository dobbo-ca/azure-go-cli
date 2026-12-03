package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
)

func TestMatchSubscriptions(t *testing.T) {
	subs := []config.Subscription{
		{ID: "11111111-1111-1111-1111-111111111111", Name: "Prod"},
		{ID: "22222222-2222-2222-2222-222222222222", Name: "Dev"},
		{ID: "33333333-3333-3333-3333-333333333333", Name: "dev"},
	}

	cases := []struct {
		name    string
		query   string
		wantIDs []string
	}{
		{"match by ID", "22222222-2222-2222-2222-222222222222", []string{"22222222-2222-2222-2222-222222222222"}},
		{"match by ID ignoring case", "AAAAAAAA-0000-0000-0000-000000000000", nil},
		{"match by name", "Prod", []string{"11111111-1111-1111-1111-111111111111"}},
		{"match by name ignoring case", "PROD", []string{"11111111-1111-1111-1111-111111111111"}},
		{"ambiguous name", "DEV", []string{"22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"}},
		{"no match", "Staging", nil},
		{"empty query", "", nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := matchSubscriptions(subs, tc.query)
			if len(got) != len(tc.wantIDs) {
				t.Fatalf("matchSubscriptions(%q) = %+v, want IDs %v", tc.query, got, tc.wantIDs)
			}
			for i := range got {
				if got[i].ID != tc.wantIDs[i] {
					t.Errorf("matchSubscriptions(%q)[%d].ID = %s, want %s", tc.query, i, got[i].ID, tc.wantIDs[i])
				}
			}
		})
	}

	upper := []config.Subscription{{ID: "AAAAAAAA-0000-0000-0000-000000000000", Name: "x"}}
	if got := matchSubscriptions(upper, "aaaaaaaa-0000-0000-0000-000000000000"); len(got) != 1 {
		t.Errorf("matchSubscriptions with a different-case ID = %+v, want one match", got)
	}
}

func TestPickDefaultSubscription(t *testing.T) {
	subs := []config.Subscription{
		{ID: "a", State: "Disabled"},
		{ID: "b", State: "Enabled"},
		{ID: "c", State: "Enabled"},
	}
	if got := pickDefaultSubscription(subs, "C"); got.ID != "c" {
		t.Errorf("previous default still present: got %s, want c", got.ID)
	}
	if got := pickDefaultSubscription(subs, "gone"); got.ID != "b" {
		t.Errorf("previous default gone: got %s, want first Enabled b", got.ID)
	}
	if got := pickDefaultSubscription(subs, ""); got.ID != "b" {
		t.Errorf("no previous default: got %s, want first Enabled b", got.ID)
	}
	disabled := []config.Subscription{{ID: "x", State: "Disabled"}, {ID: "y", State: "Warned"}}
	if got := pickDefaultSubscription(disabled, ""); got.ID != "x" {
		t.Errorf("none Enabled: got %s, want first x", got.ID)
	}
}

func TestTenantLevelAccount(t *testing.T) {
	got := tenantLevelAccount("tid")
	want := config.Subscription{ID: "tid", Name: "N/A(tenant level account)", State: "Enabled", TenantID: "tid", EnvironmentName: "AzureCloud"}
	if got != want {
		t.Errorf("tenantLevelAccount = %+v, want %+v", got, want)
	}
}

func TestKeepSubscriptions(t *testing.T) {
	tenants := []azure.TenantInfo{
		{TenantID: "t1", Subscriptions: []config.Subscription{{ID: "a"}, {ID: "b"}}},
		{TenantID: "t2", Subscriptions: []config.Subscription{{ID: "c"}}},
	}
	got := keepSubscriptions(tenants, []config.Subscription{{ID: "b"}})
	if len(got) != 1 || got[0].TenantID != "t1" || len(got[0].Subscriptions) != 1 || got[0].Subscriptions[0].ID != "b" {
		t.Errorf("keepSubscriptions = %+v, want t1 with only b", got)
	}
	if len(tenants[0].Subscriptions) != 2 {
		t.Errorf("keepSubscriptions changed its input")
	}
}

func TestCanLaunchBrowser(t *testing.T) {
	cases := []struct {
		name string
		goos string
		env  map[string]string
		want bool
	}{
		{"macOS", "darwin", nil, true},
		{"Windows", "windows", nil, true},
		{"Linux without display", "linux", nil, false},
		{"Linux with X11", "linux", map[string]string{"DISPLAY": ":0"}, true},
		{"Linux with Wayland", "linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, true},
		{"Codespaces", "linux", map[string]string{"DISPLAY": ":0", "CODESPACES": "true"}, false},
		{"Codespaces false", "darwin", map[string]string{"CODESPACES": "false"}, true},
		{"Cloud Shell", "linux", map[string]string{"DISPLAY": ":0", "ACC_CLOUD": "1"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			if got := canLaunchBrowser(tc.goos, getenv); got != tc.want {
				t.Errorf("canLaunchBrowser(%s, %v) = %v, want %v", tc.goos, tc.env, got, tc.want)
			}
		})
	}
}

func TestResolveTenant(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/contoso.com/v2.0/.well-known/openid-configuration":
			w.Write([]byte(`{"issuer":"https://login.microsoftonline.com/72f988bf-86f1-41af-91ab-2d7cd011db47/v2.0"}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"invalid_tenant"}`))
		}
	}))
	defer srv.Close()
	old := authorityHost
	authorityHost = srv.URL
	defer func() { authorityHost = old }()

	ctx := context.Background()
	got, err := resolveTenant(ctx, srv.Client(), "contoso.com")
	if err != nil || got != "72f988bf-86f1-41af-91ab-2d7cd011db47" {
		t.Errorf("resolveTenant(contoso.com) = %q, %v; want the issuer tenant ID", got, err)
	}
	guid := "00000000-0000-0000-0000-000000000001"
	if got, err := resolveTenant(ctx, srv.Client(), guid); err != nil || got != guid {
		t.Errorf("resolveTenant(GUID) = %q, %v; want it unchanged", got, err)
	}
	if _, err := resolveTenant(ctx, srv.Client(), "nope.com"); err == nil || !strings.Contains(err.Error(), "invalid_tenant") {
		t.Errorf("resolveTenant(nope.com) err = %v, want the error detail", err)
	}
}

func TestDiscoverSubscriptionsBareMode(t *testing.T) {
	// Bare --skip-subscription-discovery makes no ARM call: just the tenant.
	o := LoginOptions{Tenant: "tid", SkipSubscriptionDiscovery: true}
	got, err := discoverSubscriptions(context.Background(), nil, azidentity.AuthenticationRecord{}, "tid", o)
	if err != nil || len(got) != 1 || got[0].TenantID != "tid" || len(got[0].Subscriptions) != 0 {
		t.Errorf("discoverSubscriptions bare = %+v, %v; want one empty tenant", got, err)
	}
}

func TestLoginUsageErrors(t *testing.T) {
	cases := []struct {
		name string
		o    LoginOptions
		want string
	}{
		{"skip without tenant", LoginOptions{SkipSubscriptionDiscovery: true}, "requires '--tenant'"},
		{"skip with subscription name", LoginOptions{SkipSubscriptionDiscovery: true, Tenant: "t", Subscription: "Prod"}, "must be a subscription ID"},
		{"bad claims challenge", LoginOptions{ClaimsChallenge: "not base64!"}, "invalid --claims-challenge"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Login(context.Background(), tc.o)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Login(%+v) err = %v, want it to contain %q", tc.o, err, tc.want)
			}
		})
	}
}

func TestLoginFlags(t *testing.T) {
	cmd := NewLoginCommand()
	if err := cmd.ParseFlags([]string{"-s", "Prod", "--skip-sub", "-t", "contoso.com", "--allow-no-subscriptions", "--scope", "a/.default", "--claims-challenge", "e30="}); err != nil {
		t.Fatal(err)
	}
	if v, _ := cmd.Flags().GetString("subscription"); v != "Prod" {
		t.Errorf("-s = %q, want Prod", v)
	}
	if v, _ := cmd.Flags().GetBool("skip-subscription-discovery"); !v {
		t.Errorf("--skip-sub did not set --skip-subscription-discovery")
	}
	if v, _ := cmd.Flags().GetBool("allow-no-subscriptions"); !v {
		t.Errorf("--allow-no-subscriptions not set")
	}
	if v, _ := cmd.Flags().GetStringSlice("scope"); len(v) != 1 || v[0] != "a/.default" {
		t.Errorf("--scope = %v", v)
	}
	if v, _ := cmd.Flags().GetString("claims-challenge"); v != "e30=" {
		t.Errorf("--claims-challenge = %q", v)
	}
}

func TestClassifyTenants(t *testing.T) {
	infos := []azure.TenantInfo{
		{TenantID: "home"}, // no subscriptions, listed first
		{TenantID: "mfa", NeedsMFA: true},
		{TenantID: "guest", Subscriptions: []config.Subscription{{ID: "sub-1", State: "Enabled", TenantID: "guest"}}},
	}

	active, mfa, pickable := classifyTenants(infos, true)
	if len(active) != 2 || active[0].TenantID != "guest" || active[1].TenantID != "home" {
		t.Fatalf("active = %+v, want guest then the tenant level home", active)
	}
	if active[1].Subscriptions[0].Name != tenantLevelAccountName {
		t.Errorf("home account = %+v, want a tenant level account", active[1].Subscriptions)
	}
	if len(mfa) != 1 || mfa[0].TenantID != "mfa" || len(pickable) != 3 || pickable[0].TenantID != "home" {
		t.Errorf("mfa = %+v, pickable = %+v", mfa, pickable)
	}
	// Python extends the list with tenant level accounts, so the default is
	// the real subscription.
	if got := pickDefaultSubscription(azure.GetAllSubscriptions(active), ""); got.ID != "sub-1" {
		t.Errorf("default = %s, want sub-1", got.ID)
	}
	if infos[0].Subscriptions != nil {
		t.Errorf("classifyTenants changed its input")
	}

	active, _, pickable = classifyTenants(infos, false)
	if len(active) != 1 || active[0].TenantID != "guest" || len(pickable) != 2 {
		t.Errorf("without tenant level: active = %+v, pickable = %+v", active, pickable)
	}
}

func TestScopesWithArgs(t *testing.T) {
	got, err := scopesWithArgs([]string{"a"}, true, []string{"b", "c"})
	if err != nil || strings.Join(got, " ") != "a b c" {
		t.Errorf("space-separated --scope = %v, %v; want a b c", got, err)
	}
	if got, err := scopesWithArgs([]string{"a"}, true, nil); err != nil || len(got) != 1 {
		t.Errorf("single --scope = %v, %v", got, err)
	}
	if _, err := scopesWithArgs(nil, false, []string{"stray"}); err == nil || !strings.Contains(err.Error(), "unrecognized arguments: stray") {
		t.Errorf("positional without --scope err = %v, want unrecognized arguments", err)
	}
}
