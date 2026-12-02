package account

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/spf13/cobra"
)

func TestCheckTenantFlags(t *testing.T) {
	if checkTenantFlags("sub", "ten") == nil {
		t.Fatal("expected conflict error")
	}
	if checkTenantFlags("sub", "") != nil || checkTenantFlags("", "ten") != nil {
		t.Fatal("unexpected error")
	}
}

func TestResolveResource(t *testing.T) {
	if r, err := resolveResource("", "oss-rdbms"); err != nil || r != "https://ossrdbms-aad.database.windows.net" {
		t.Fatalf("oss-rdbms: got %q, %v", r, err)
	}
	if r, err := resolveResource("https://vault.azure.net", ""); err != nil || r != "https://vault.azure.net" {
		t.Fatalf("passthrough: got %q, %v", r, err)
	}
	// Python ignores --resource-type when --resource is given.
	if r, err := resolveResource("https://vault.azure.net", "arm"); err != nil || r != "https://vault.azure.net" {
		t.Fatalf("both: got %q, %v", r, err)
	}
	if _, err := resolveResource("", "bogus"); err == nil {
		t.Fatal("expected invalid type error")
	}
}

func TestTokenResponse(t *testing.T) {
	exp := time.Date(2026, 12, 1, 18, 30, 0, 0, time.UTC)
	tok := azcore.AccessToken{Token: "tok", ExpiresOn: exp}

	got := tokenResponse(tok, "sub", "ten")
	want := TokenResponse{
		AccessToken:  "tok",
		ExpiresOn:    exp.Local().Format("2006-01-02 15:04:05.000000"),
		ExpiresOnTS:  exp.Unix(),
		Subscription: "sub",
		Tenant:       "ten",
		TokenType:    "Bearer",
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}

	// expiresOn is local time, not the UTC the broker hands back.
	defer func(l *time.Location) { time.Local = l }(time.Local)
	time.Local = time.FixedZone("X", -8*3600)
	if got := tokenResponse(tok, "", "ten").ExpiresOn; got != "2026-12-01 10:30:00.000000" {
		t.Errorf("expiresOn = %q, want local time", got)
	}
}

func TestScopeArgs(t *testing.T) {
	run := func(argv ...string) ([]string, error) {
		var scopes []string
		var err error
		c := &cobra.Command{Use: "x", RunE: func(cmd *cobra.Command, args []string) error {
			scopes, err = scopeArgs(cmd, args)
			return nil
		}}
		c.Flags().StringArray("scope", nil, "")
		c.SetArgs(argv)
		if e := c.Execute(); e != nil {
			return nil, e
		}
		return scopes, err
	}
	got, err := run("--scope", "a", "b")
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("--scope a b: got %v, %v", got, err)
	}
	got, err = run("--scope", "a,b")
	if err != nil || !reflect.DeepEqual(got, []string{"a,b"}) {
		t.Errorf("--scope a,b: got %v, %v (Python doesn't split on commas)", got, err)
	}
	if _, err = run("stray"); err == nil || !strings.Contains(err.Error(), "unrecognized arguments: stray") {
		t.Errorf("positional without --scope: got %v", err)
	}
}

func TestSubscriptionAliasLastWins(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"-n", "B", "-s", "A"}, "A"},
		{[]string{"--subscription", "A", "--name", "B"}, "B"},
	} {
		var sub string
		c := &cobra.Command{Use: "x", RunE: func(*cobra.Command, []string) error { return nil }}
		c.Flags().StringVarP(&sub, "subscription", "s", "", "")
		c.Flags().StringVarP(&sub, "name", "n", "", "")
		c.SetArgs(tc.argv)
		if err := c.Execute(); err != nil || sub != tc.want {
			t.Errorf("%v: got %q, %v; want %q", tc.argv, sub, err, tc.want)
		}
	}
}
