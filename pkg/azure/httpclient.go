package azure

import "net/http"

// UserAgent identifies this CLI in Entra ID sign-in logs. Without it, MSAL
// requests show as "Go-http-client/1.1", which looks like token theft.
const UserAgent = "azure-go-cli"

type uaTransport struct{ base http.RoundTripper }

func (t uaTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("User-Agent", UserAgent)
	return t.base.RoundTrip(r)
}

// HTTPClient is the HTTP client for every MSAL public client in this CLI.
var HTTPClient = &http.Client{Transport: uaTransport{http.DefaultTransport}}
