package azure

import (
	"context"
	"crypto"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/confidential"
)

// ServicePrincipalEntry is one service principal login, persisted in our
// Go-only secret store. Keys match Python's ServicePrincipalAuth entries
// (auth/identity.py); exactly one of ClientSecret, Certificate or
// ClientAssertion is set.
type ServicePrincipalEntry struct {
	ClientID        string `json:"client_id"`
	Tenant          string `json:"tenant"`
	ClientSecret    string `json:"client_secret,omitempty"`
	Certificate     string `json:"certificate,omitempty"`
	UseCertSNIssuer bool   `json:"use_cert_sn_issuer,omitempty"`
	ClientAssertion string `json:"client_assertion,omitempty"`
}

// BuildServicePrincipalEntry mirrors ServicePrincipalAuth.build_credential:
// the secret wins over the certificate, which wins over the federated token.
// The certificate path is stored with ~ expanded.
func BuildServicePrincipalEntry(tenant, clientID, secret, certificate string, useCertSNIssuer bool, assertion string) ServicePrincipalEntry {
	e := ServicePrincipalEntry{ClientID: clientID, Tenant: tenant}
	switch {
	case secret != "":
		e.ClientSecret = secret
	case certificate != "":
		e.Certificate = expandHome(certificate)
		e.UseCertSNIssuer = useCertSNIssuer
	case assertion != "":
		e.ClientAssertion = assertion
	}
	return e
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~"+string(os.PathSeparator)) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

// anyTenant lets a request's TenantID (e.g. aks get-token --tenant-id) pick
// another tenant: Python builds an SP credential for any requested tenant.
var anyTenant = []string{"*"}

// Credential builds the azidentity credential for this entry. tenant
// overrides the entry's tenant (cross-tenant requests, like Python's
// get_service_principal_credential); empty keeps it.
func (e ServicePrincipalEntry) Credential(tenant string, opts azcore.ClientOptions) (azcore.TokenCredential, error) {
	if tenant == "" {
		tenant = e.Tenant
	}
	switch {
	case e.ClientSecret != "":
		return azidentity.NewClientSecretCredential(tenant, e.ClientID, e.ClientSecret,
			&azidentity.ClientSecretCredentialOptions{ClientOptions: opts, AdditionallyAllowedTenants: anyTenant})
	case e.Certificate != "":
		certs, key, err := e.loadCertificate()
		if err != nil {
			return nil, err
		}
		return azidentity.NewClientCertificateCredential(tenant, e.ClientID, certs, key,
			&azidentity.ClientCertificateCredentialOptions{ClientOptions: opts, SendCertificateChain: e.UseCertSNIssuer, AdditionallyAllowedTenants: anyTenant})
	case e.ClientAssertion != "":
		assertion := e.ClientAssertion
		return azidentity.NewClientAssertionCredential(tenant, e.ClientID,
			func(context.Context) (string, error) { return assertion, nil },
			&azidentity.ClientAssertionCredentialOptions{ClientOptions: opts, AdditionallyAllowedTenants: anyTenant})
	}
	return nil, fmt.Errorf("service principal %s has no secret, certificate or federated token", e.ClientID)
}

// loadCertificate reads the certificate file, as Python reads it for every
// credential it builds.
func (e ServicePrincipalEntry) loadCertificate() ([]*x509.Certificate, crypto.PrivateKey, error) {
	data, err := os.ReadFile(e.Certificate)
	if err != nil {
		return nil, nil, fmt.Errorf("Invalid certificate, please use a valid PEM file. Error detail: %v", err)
	}
	certs, key, err := azidentity.ParseCertificates(data, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("Invalid certificate, please use a valid PEM file. Error detail: %v", err)
	}
	return certs, key, nil
}

// SSHCertificate gets an Entra SSH certificate for this service principal in
// tenant: a client credentials request carrying token_type=ssh-cert,
// req_cnf and key_id, as Python's get_msal_token does through
// acquire_token_for_client(scopes, data=...). azidentity cannot add form
// fields, so this uses MSAL's confidential client directly.
func (e ServicePrincipalEntry) SSHCertificate(ctx context.Context, tenant, scope, reqCnf, keyID string, opts ...confidential.Option) (string, error) {
	var cred confidential.Credential
	var err error
	switch {
	case e.ClientSecret != "":
		cred, err = confidential.NewCredFromSecret(e.ClientSecret)
	case e.Certificate != "":
		certs, key, lerr := e.loadCertificate()
		if lerr != nil {
			return "", lerr
		}
		cred, err = confidential.NewCredFromCert(certs, key)
		if e.UseCertSNIssuer {
			opts = append(opts, confidential.WithX5C())
		}
	case e.ClientAssertion != "":
		assertion := e.ClientAssertion
		cred = confidential.NewCredFromAssertionCallback(func(context.Context, confidential.AssertionRequestOptions) (string, error) {
			return assertion, nil
		})
	default:
		return "", fmt.Errorf("service principal %s has no secret, certificate or federated token", e.ClientID)
	}
	if err != nil {
		return "", err
	}
	client, err := confidential.New("https://login.microsoftonline.com/"+tenant, e.ClientID, cred, opts...)
	if err != nil {
		return "", err
	}
	res, err := client.AcquireTokenByCredential(ctx, []string{scope},
		confidential.WithAuthenticationScheme(sshCertScheme{reqCnf: reqCnf, keyID: keyID}))
	if err != nil {
		return "", AADError(err)
	}
	return res.AccessToken, nil
}

// sshCertScheme adds the SSH certificate request fields to a token request.
type sshCertScheme struct{ reqCnf, keyID string }

func (s sshCertScheme) TokenRequestParams() map[string]string {
	return map[string]string{"token_type": "ssh-cert", "req_cnf": s.reqCnf, "key_id": s.keyID}
}
func (s sshCertScheme) KeyID() string                             { return s.keyID }
func (sshCertScheme) FormatAccessToken(at string) (string, error) { return at, nil }
func (sshCertScheme) AccessTokenType() string                     { return "ssh-cert" }

// Managed identity ID types, as stored in user.assignedIdentityInfo
// (Python's ManagedIdentityAuth).
const (
	MISystemAssigned = "MSI"
	MIClientID       = "MSIClient"
	MIObjectID       = "MSIObject"
	MIResourceID     = "MSIResource"

	SystemAssignedIdentity = "systemAssignedIdentity"
	UserAssignedIdentity   = "userAssignedIdentity"
)

// ParseManagedIdentityIDs mirrors ManagedIdentityAuth.parse_ids.
func ParseManagedIdentityIDs(clientID, objectID, resourceID string) (idType, idValue string, err error) {
	n := 0
	for _, v := range []string{clientID, objectID, resourceID} {
		if v != "" {
			n++
		}
	}
	switch {
	case n > 1:
		return "", "", fmt.Errorf("Usage error: Provide only one of --client-id, --object-id, --resource-id.")
	case clientID != "":
		return MIClientID, clientID, nil
	case objectID != "":
		return MIObjectID, objectID, nil
	case resourceID != "":
		return MIResourceID, resourceID, nil
	}
	return MISystemAssigned, "", nil
}

// AssignedIdentityInfo is the profile's user.assignedIdentityInfo value:
// "MSI" or "<type>-<value>".
func AssignedIdentityInfo(idType, idValue string) string {
	if idValue == "" {
		return idType
	}
	return idType + "-" + idValue
}

// ManagedIdentityCredential builds the credential for an assignedIdentityInfo
// value (the inverse of AssignedIdentityInfo). Empty means system-assigned:
// Python reads only user.name for systemAssignedIdentity accounts.
func ManagedIdentityCredential(info string, opts azcore.ClientOptions) (azcore.TokenCredential, error) {
	idType, idValue, _ := strings.Cut(info, "-")
	o := &azidentity.ManagedIdentityCredentialOptions{ClientOptions: opts}
	switch idType {
	case MISystemAssigned, "":
	case MIClientID:
		o.ID = azidentity.ClientID(idValue)
	case MIObjectID:
		o.ID = azidentity.ObjectID(idValue)
	case MIResourceID:
		o.ID = azidentity.ResourceID(idValue)
	default:
		return nil, fmt.Errorf("Unrecognized managed identity ID type '%s'", idType)
	}
	return azidentity.NewManagedIdentityCredential(o)
}

// TenantFromAccessToken reads the unverified "tid" claim, like Python's
// login_with_managed_identity does to find the identity's tenant.
func TenantFromAccessToken(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("access token is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return "", fmt.Errorf("failed to decode access token: %w", err)
	}
	var claims struct {
		TID string `json:"tid"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", fmt.Errorf("failed to decode access token: %w", err)
	}
	if claims.TID == "" {
		return "", fmt.Errorf("access token has no tenant (tid) claim")
	}
	return claims.TID, nil
}
