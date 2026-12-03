package azure

import "testing"

func TestLoginAuthority(t *testing.T) {
	defer SetLoginOptions(LoginOptions{})

	SetLoginOptions(LoginOptions{})
	if got := LoginAuthorizeURL(); got != "https://login.microsoftonline.com/organizations/oauth2/v2.0/authorize" {
		t.Errorf("LoginAuthorizeURL() = %s", got)
	}
	def := []string{"https://management.azure.com/.default"}
	if got := loginScopes(def); len(got) != 1 || got[0] != def[0] {
		t.Errorf("loginScopes() = %v, want the ARM scope", got)
	}

	SetLoginOptions(LoginOptions{Tenant: "tid", Scopes: []string{"https://graph.microsoft.com/.default"}})
	if got := LoginAuthorizeURL(); got != "https://login.microsoftonline.com/tid/oauth2/v2.0/authorize" {
		t.Errorf("LoginAuthorizeURL() with tenant = %s", got)
	}
	if got := loginScopes(def); len(got) != 1 || got[0] != "https://graph.microsoft.com/.default" {
		t.Errorf("loginScopes() = %v, want --scope", got)
	}
}

func TestWithMSAPassthrough(t *testing.T) {
	got := withMSAPassthrough(nil)
	if got["msal_request_type"] != "consumer_passthrough" || len(got) != 1 {
		t.Errorf("withMSAPassthrough(nil) = %v", got)
	}
	in := map[string]string{"token_type": "ssh-cert"}
	got = withMSAPassthrough(in)
	if _, ok := got["msal_request_type"]; ok || got["token_type"] != "ssh-cert" {
		t.Errorf("withMSAPassthrough(ssh-cert) = %v, want no passthrough", got)
	}
	got = withMSAPassthrough(map[string]string{"client_session": "s"})
	if got["msal_request_type"] != "consumer_passthrough" || got["client_session"] != "s" {
		t.Errorf("withMSAPassthrough(extra) = %v", got)
	}
	if len(in) != 1 {
		t.Errorf("withMSAPassthrough changed its input")
	}
}
