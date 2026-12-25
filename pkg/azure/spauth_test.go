package azure

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/confidential"
)

const testClientID = "11111111-2222-3333-4444-555555555555"

// fakeEntra answers discovery, and records and answers every token request.
type fakeEntra struct{ tokenReqs []*http.Request }

func (f *fakeEntra) Do(req *http.Request) (*http.Response, error) {
	body := `{"authorization_endpoint":"https://login.microsoftonline.com/` + testTenant + `/oauth2/v2.0/authorize","token_endpoint":"https://login.microsoftonline.com/` + testTenant + `/oauth2/v2.0/token","issuer":"https://login.microsoftonline.com/` + testTenant + `/v2.0"}`
	switch {
	case strings.Contains(req.URL.Path, "discovery/instance"):
		body = `{"tenant_discovery_endpoint":"https://login.microsoftonline.com/` + testTenant + `/v2.0/.well-known/openid-configuration","metadata":[{"preferred_network":"login.microsoftonline.com","preferred_cache":"login.windows.net","aliases":["login.microsoftonline.com","login.windows.net"]}]}`
	case strings.HasSuffix(req.URL.Path, "/token") || strings.Contains(req.URL.Path, "/metadata/identity"):
		if req.Body != nil {
			b, _ := io.ReadAll(req.Body)
			req.Form, _ = url.ParseQuery(string(b))
		}
		f.tokenReqs = append(f.tokenReqs, req)
		exp := time.Now().Add(time.Hour).Unix()
		body = `{"access_token":"tok","token_type":"Bearer","expires_in":3600,"expires_on":"` + big.NewInt(exp).String() + `","resource":"https://management.azure.com/"}`
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func getToken(t *testing.T, cred azcore.TokenCredential) {
	t.Helper()
	tok, err := cred.GetToken(context.Background(), policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}})
	if err != nil {
		t.Fatal(err)
	}
	if tok.Token != "tok" {
		t.Fatalf("token = %q", tok.Token)
	}
}

func TestServicePrincipalSecretCredential(t *testing.T) {
	fake := &fakeEntra{}
	e := BuildServicePrincipalEntry(testTenant, testClientID, "s3cret", "", false, "")
	cred, err := e.Credential("", azcore.ClientOptions{Transport: fake})
	if err != nil {
		t.Fatal(err)
	}
	getToken(t, cred)
	r := fake.tokenReqs[0]
	if !strings.Contains(r.URL.Path, testTenant) || r.Form.Get("client_secret") != "s3cret" || r.Form.Get("client_id") != testClientID {
		t.Errorf("token request %s form %v", r.URL, r.Form)
	}
}

func TestServicePrincipalAssertionCredential(t *testing.T) {
	fake := &fakeEntra{}
	e := BuildServicePrincipalEntry(testTenant, testClientID, "", "", false, "oidc-jwt")
	cred, err := e.Credential("", azcore.ClientOptions{Transport: fake})
	if err != nil {
		t.Fatal(err)
	}
	getToken(t, cred)
	if got := fake.tokenReqs[0].Form.Get("client_assertion"); got != "oidc-jwt" {
		t.Errorf("client_assertion = %q", got)
	}
}

// writeTestPEM writes a self-signed certificate and its key to one PEM file.
func writeTestPEM(t *testing.T) string {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "sp"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, _ := x509.MarshalPKCS8PrivateKey(key)
	p := filepath.Join(t.TempDir(), "sp.pem")
	data := append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestServicePrincipalCertificateCredentialX5C(t *testing.T) {
	pemPath := writeTestPEM(t)
	for _, sn := range []bool{false, true} {
		fake := &fakeEntra{}
		e := BuildServicePrincipalEntry(testTenant, testClientID, "", pemPath, sn, "")
		cred, err := e.Credential("", azcore.ClientOptions{Transport: fake})
		if err != nil {
			t.Fatal(err)
		}
		getToken(t, cred)
		assertion := fake.tokenReqs[0].Form.Get("client_assertion")
		hdr, err := base64.RawURLEncoding.DecodeString(strings.Split(assertion, ".")[0])
		if err != nil {
			t.Fatal(err)
		}
		var h map[string]any
		_ = json.Unmarshal(hdr, &h)
		if _, has := h["x5c"]; has != sn {
			t.Errorf("use_cert_sn_issuer=%v: x5c present=%v (header %s)", sn, has, hdr)
		}
	}
}

func TestServicePrincipalBadCertificate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bad.pem")
	_ = os.WriteFile(p, []byte("not a pem"), 0600)
	_, err := BuildServicePrincipalEntry(testTenant, testClientID, "", p, false, "").Credential("", azcore.ClientOptions{})
	if err == nil || !strings.HasPrefix(err.Error(), "Invalid certificate, please use a valid PEM file. Error detail:") {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildServicePrincipalEntryPrecedence(t *testing.T) {
	e := BuildServicePrincipalEntry("t", "c", "sec", "/c.pem", true, "a")
	if e.ClientSecret != "sec" || e.Certificate != "" || e.ClientAssertion != "" || e.UseCertSNIssuer {
		t.Errorf("secret must win: %+v", e)
	}
	home, _ := os.UserHomeDir()
	if e := BuildServicePrincipalEntry("t", "c", "", "~/c.pem", false, ""); e.Certificate != filepath.Join(home, "c.pem") {
		t.Errorf("certificate = %q", e.Certificate)
	}
}

func TestParseManagedIdentityIDs(t *testing.T) {
	cases := []struct{ c, o, r, typ, val, info string }{
		{"", "", "", MISystemAssigned, "", "MSI"},
		{"cid", "", "", MIClientID, "cid", "MSIClient-cid"},
		{"", "oid", "", MIObjectID, "oid", "MSIObject-oid"},
		{"", "", "/sub/x", MIResourceID, "/sub/x", "MSIResource-/sub/x"},
	}
	for _, c := range cases {
		typ, val, err := ParseManagedIdentityIDs(c.c, c.o, c.r)
		if err != nil || typ != c.typ || val != c.val || AssignedIdentityInfo(typ, val) != c.info {
			t.Errorf("%+v: got %s %s %v", c, typ, val, err)
		}
	}
	_, _, err := ParseManagedIdentityIDs("a", "b", "")
	if err == nil || err.Error() != "Usage error: Provide only one of --client-id, --object-id, --resource-id." {
		t.Errorf("err = %v", err)
	}
}

func TestManagedIdentityCredentialUserAssigned(t *testing.T) {
	t.Setenv("IDENTITY_ENDPOINT", "")
	t.Setenv("MSI_ENDPOINT", "")
	fake := &fakeEntra{}
	cred, err := ManagedIdentityCredential("MSIClient-"+testClientID, azcore.ClientOptions{Transport: fake})
	if err != nil {
		t.Fatal(err)
	}
	getToken(t, cred)
	r := fake.tokenReqs[len(fake.tokenReqs)-1]
	if r.URL.Query().Get("client_id") != testClientID {
		t.Errorf("IMDS request %s has no client_id", r.URL)
	}
	if _, err := ManagedIdentityCredential("", azcore.ClientOptions{}); err != nil {
		t.Errorf("empty info (system-assigned) rejected: %v", err)
	}
	if _, err := ManagedIdentityCredential("Bogus-x", azcore.ClientOptions{}); err == nil {
		t.Error("unknown ID type accepted")
	}
}

func TestTenantFromAccessToken(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"tid":"` + testTenant + `"}`))
	tid, err := TenantFromAccessToken("h." + payload + ".s")
	if err != nil || tid != testTenant {
		t.Fatalf("tid=%q err=%v", tid, err)
	}
	if _, err := TenantFromAccessToken("opaque"); err == nil {
		t.Error("non-JWT accepted")
	}
}

func TestServicePrincipalStore(t *testing.T) {
	s := &ServicePrincipalStore{Path: filepath.Join(t.TempDir(), "sub", "service_principal_entries-go.json")}
	if _, err := s.Load("c1", "t1"); err == nil || !strings.Contains(err.Error(), "Run `az login` for this service principal.") {
		t.Fatalf("empty store: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Save(ServicePrincipalEntry{ClientID: "c1", Tenant: "t1", ClientSecret: "old"}))
	must(s.Save(ServicePrincipalEntry{ClientID: "c1", Tenant: "t1", ClientSecret: "new"}))
	must(s.Save(ServicePrincipalEntry{ClientID: "c2", Tenant: "t1", ClientAssertion: "a"}))

	if fi, err := os.Stat(s.Path); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0600 {
		t.Fatalf("store mode: %v %v", fi.Mode(), err)
	}
	if e, err := s.Load("c1", "t1"); err != nil || e.ClientSecret != "new" {
		t.Fatalf("Load replaced entry: %+v %v", e, err)
	}
	// Another tenant falls back to the client's first entry, aimed at the
	// requested tenant.
	if e, err := s.Load("c1", "t2"); err != nil || e.Tenant != "t2" || e.ClientSecret != "new" {
		t.Fatalf("fallback: %+v %v", e, err)
	}
	must(s.Remove("c1"))
	if _, err := s.Load("c1", "t1"); err == nil {
		t.Fatal("c1 still present after Remove")
	}
	if _, err := s.Load("c2", "t1"); err != nil {
		t.Fatal("Remove dropped c2")
	}
	must(s.Remove("missing"))
	must(s.Clear())
	must(s.Clear())
	if _, err := os.Stat(s.Path); !os.IsNotExist(err) {
		t.Fatal("Clear left the file")
	}
}

func TestServicePrincipalStoreConcurrentSaves(t *testing.T) {
	s := &ServicePrincipalStore{Path: filepath.Join(t.TempDir(), "service_principal_entries-go.json")}
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- s.Save(ServicePrincipalEntry{ClientID: big.NewInt(int64(i)).String(), Tenant: "t", ClientSecret: "x"})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	entries, err := s.load()
	if err != nil || len(entries) != 20 {
		t.Fatalf("entries = %d, err = %v", len(entries), err)
	}
	if left, _ := filepath.Glob(s.Path + "*"); len(left) != 1 {
		t.Errorf("leftover temp or lock files: %v", left)
	}
}

func TestAADErrorIndentedBody(t *testing.T) {
	raw := "ClientSecretCredential authentication failed.\nRESPONSE 401\n{\n  \"error\": \"invalid_client\",\n  \"error_description\": \"AADSTS7000215: Invalid client secret provided.\"\n}\n"
	if got := AADError(errors.New(raw)).Error(); !strings.HasPrefix(got, "AADSTS7000215: Invalid client secret provided.\nThe error may be caused by passing a service principal certificate with --password.") {
		t.Errorf("AADError = %q", got)
	}
	if got := AADError(errors.New("plain")).Error(); got != "plain" {
		t.Errorf("AADError = %q", got)
	}
}

func TestServicePrincipalSSHCertificate(t *testing.T) {
	fake := &fakeEntra{}
	e := BuildServicePrincipalEntry(testTenant, testClientID, "s3cret", "", false, "")
	cert, err := e.SSHCertificate(context.Background(), testTenant, "https://pas.windows.net/CheckMyAccess/Linux/.default", `{"kty":"RSA"}`, "kid1",
		confidential.WithHTTPClient(fakeHTTPClient{fake}), confidential.WithInstanceDiscovery(false))
	if err != nil {
		t.Fatal(err)
	}
	if cert != "tok" {
		t.Errorf("cert = %q", cert)
	}
	f := fake.tokenReqs[len(fake.tokenReqs)-1].Form
	if f.Get("grant_type") != "client_credentials" || f.Get("token_type") != "ssh-cert" || f.Get("req_cnf") != `{"kty":"RSA"}` || f.Get("key_id") != "kid1" || f.Get("client_secret") != "s3cret" {
		t.Errorf("form = %v", f)
	}
}

// fakeHTTPClient adapts fakeEntra to MSAL's HTTP client interface.
type fakeHTTPClient struct{ f *fakeEntra }

func (c fakeHTTPClient) Do(r *http.Request) (*http.Response, error) { return c.f.Do(r) }
func (fakeHTTPClient) CloseIdleConnections()                        {}
