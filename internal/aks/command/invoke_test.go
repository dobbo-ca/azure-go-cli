package command

import (
	"context"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v6"
)

type fakeCred struct{ scopes []string }

func (f *fakeCred) GetToken(_ context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	f.scopes = o.Scopes
	return azcore.AccessToken{Token: "tok", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestAADClusterToken(t *testing.T) {
	aad := func(managed *bool) armcontainerservice.ManagedCluster {
		return armcontainerservice.ManagedCluster{Properties: &armcontainerservice.ManagedClusterProperties{
			AADProfile: &armcontainerservice.ManagedClusterAADProfile{Managed: managed}}}
	}
	cases := []struct {
		name string
		mc   armcontainerservice.ManagedCluster
		want bool
	}{
		{"managed", aad(to.Ptr(true)), true},
		{"not managed", aad(to.Ptr(false)), false},
		{"no aad profile", armcontainerservice.ManagedCluster{Properties: &armcontainerservice.ManagedClusterProperties{}}, false},
		{"no properties", armcontainerservice.ManagedCluster{}, false},
	}
	for _, c := range cases {
		f := &fakeCred{}
		got, err := aadClusterToken(context.Background(), f, c.mc)
		if err != nil || (got != nil) != c.want {
			t.Fatalf("%s: got %v, err %v", c.name, got, err)
		}
		if c.want && (*got != "tok" || f.scopes[0] != "6dae42f8-4368-4678-94ff-3960e28e3630/.default") {
			t.Fatalf("%s: wrong token or scope: %v %v", c.name, *got, f.scopes)
		}
	}
}
