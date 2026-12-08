package azure

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Without a User-Agent, Entra sign-in logs show Go-http-client/1.1.
func TestNewPublicClientSendsUserAgent(t *testing.T) {
	var got []string
	orig := HTTPClient.Transport
	defer func() { HTTPClient.Transport = orig }()
	HTTPClient.Transport = uaTransport{roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.Header.Get("User-Agent"))
		return nil, errors.New("no network in tests")
	})}

	client, err := NewPublicClient("client-id", public.WithAuthority("https://login.microsoftonline.com/common"))
	if err != nil {
		t.Fatal(err)
	}
	// Fails at the first request, which is all this test needs.
	_, _ = client.AcquireTokenByAuthCode(context.Background(), "code", "http://localhost", []string{"scope"})

	if len(got) == 0 || got[0] != UserAgent {
		t.Fatalf("User-Agent of MSAL requests = %q, want %q", got, UserAgent)
	}
}
