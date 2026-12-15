package nodepool

import (
	"context"
	"net/http"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v6"
)

type recordTransport struct{ req *http.Request }

func (r *recordTransport) Do(req *http.Request) (*http.Response, error) {
	r.req = req
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: req, Header: http.Header{}}, nil
}

type fakeCred struct{}

func (fakeCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "t"}, nil
}

func TestDeleteOptionsIgnorePDB(t *testing.T) {
	for _, tt := range []struct {
		ignore bool
		want   string
	}{{true, "true"}, {false, ""}} {
		rec := &recordTransport{}
		client, err := armcontainerservice.NewAgentPoolsClient("sub", fakeCred{}, &arm.ClientOptions{
			ClientOptions: policy.ClientOptions{Transport: rec},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.BeginDelete(context.Background(), "rg", "cluster", "pool", deleteOptions(tt.ignore)); err != nil {
			t.Fatal(err)
		}
		q := rec.req.URL.Query()
		if got := q.Get("ignore-pod-disruption-budget"); got != tt.want {
			t.Errorf("ignore=%v: ignore-pod-disruption-budget = %q, want %q", tt.ignore, got, tt.want)
		}
		if tt.want == "" && q.Has("ignore-pod-disruption-budget") {
			t.Errorf("ignore=false: query param must be absent")
		}
	}
}
