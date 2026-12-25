package bastion

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/cache"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
	"github.com/cdobbyn/azure-go-cli/internal/network/bastion/sshkeys"
	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
	"github.com/cdobbyn/azure-go-cli/pkg/logger"
)

// Cloud-specific AAD scopes for SSH certificate requests
var cloudScopes = map[string]string{
	"azurecloud":        "https://pas.windows.net/CheckMyAccess/Linux/.default",
	"azurechinacloud":   "https://pas.chinacloudapi.cn/CheckMyAccess/Linux/.default",
	"azureusgovernment": "https://pasff.usgovcloudapi.net/CheckMyAccess/Linux/.default",
}

// GetAADSSHCertificate requests an SSH certificate from Azure AD
func GetAADSSHCertificate(ctx context.Context, cred azcore.TokenCredential, keyPair *sshkeys.KeyPair, cloudName string) (string, error) {
	// Get scope for cloud
	scope, ok := cloudScopes[cloudName]
	if !ok {
		return "", fmt.Errorf("unsupported cloud: %s (supported: azurecloud, azurechinacloud, azureusgovernment)", cloudName)
	}

	logger.Debug("Requesting SSH certificate from AAD for cloud: %s", cloudName)
	logger.Debug("Using scope: %s", scope)

	// Create certificate request data
	certReq, err := sshkeys.CreateCertificateRequest(keyPair)
	if err != nil {
		return "", fmt.Errorf("failed to create certificate request: %w", err)
	}

	return RequestAADSSHCertificate(ctx, cred, scope, certReq, cloudName)
}

// RequestAADSSHCertificate requests an SSH certificate for a prepared
// request, letting callers choose the scope and JWK encoding.
func RequestAADSSHCertificate(ctx context.Context, cred azcore.TokenCredential, scope string, certReq *sshkeys.CertificateRequest, cloudName string) (string, error) {
	logger.Debug("Certificate request key_id: %s", certReq.KeyID)

	// Service principal and managed identity logins have no user in the
	// MSAL cache: the service principal asks for the certificate itself.
	if cert, ok, err := azure.IdentitySSHCertificate(ctx, scope, certReq.ReqCnf, certReq.KeyID); ok {
		return cert, err
	}

	// Broker logins keep no refresh token in the MSAL cache file.
	if b, ok := cred.(*azure.BrokerCredential); ok {
		return b.SSHCertificate(ctx, scope, certReq.ReqCnf, certReq.KeyID)
	}

	// Redeem the cached refresh token with the cert request data, as Python
	// does with profile.get_msal_token(scopes, data).
	return requestSSHCertWithToken(ctx, scope, certReq, cloudName)
}

// requestSSHCertWithToken uses MSAL to request an SSH certificate with JWK claims
func requestSSHCertWithToken(ctx context.Context, scope string, certReq *sshkeys.CertificateRequest, cloudName string) (string, error) {
	logger.Debug("Requesting SSH certificate using MSAL with claims")

	// Try to use MSAL with cached credentials. In the default login mode this
	// is our own MSAL cache (same well-known client ID as Azure CLI); in
	// azure-cli mode it's the Python Azure CLI's cache, since we never
	// populate our own. Both are only read here, never written.
	azureCLIMode := azure.AuthMode() == azure.AuthModeAzureCLI
	var cacheFile string
	if azureCLIMode {
		dir, err := config.Dir()
		if err != nil {
			return "", err
		}
		// The Python CLI encrypts its cache on Windows, as .bin, unless
		// core.encrypt_token_cache is off.
		cacheFile = filepath.Join(dir, "msal_token_cache.json")
		if bin := filepath.Join(dir, "msal_token_cache.bin"); runtime.GOOS == "windows" {
			if _, err := os.Stat(bin); err == nil {
				cacheFile = bin
			}
		}
	} else {
		var err error
		if cacheFile, err = config.MSALCachePath(); err != nil {
			return "", err
		}
	}

	logger.Debug("Looking for MSAL cache at: %s", cacheFile)

	// Check if cache exists
	if _, err := os.Stat(cacheFile); os.IsNotExist(err) {
		if azureCLIMode {
			return "", fmt.Errorf(`no Python Azure CLI login found at %s. --auth-type aad borrows its cached tokens; sign in with the Python Azure CLI (not this binary) and try again`, cacheFile)
		}
		return "", fmt.Errorf(`no Azure CLI login found. Please login first with:
    az login

Then try again. The SSH certificate request requires access to your cached Azure credentials.`)
	}

	// Create MSAL public client
	// The client ID for Azure CLI is a well-known constant
	azureCliClientID := "04b07795-8ddb-461a-bbee-02f9e1bf7b46"

	client, err := azure.NewPublicClient(azureCliClientID,
		public.WithAuthority("https://login.microsoftonline.com/common"),
		public.WithCache(&fileCache{path: cacheFile}))
	if err != nil {
		return "", fmt.Errorf("failed to create MSAL client: %w", err)
	}

	// Create claims JSON with certificate request data
	// Based on Azure SSH cert protocol, we need req_cnf in the access_token
	// The JWK needs to be embedded as a JSON object
	claims := map[string]interface{}{
		"access_token": map[string]interface{}{
			"req_cnf": json.RawMessage(certReq.ReqCnf),
		},
	}

	claimsBytes, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("failed to marshal claims: %w", err)
	}
	claimsJSON := string(claimsBytes)

	logger.Debug("Claims JSON: %s", claimsJSON)

	// Get accounts
	accounts, err := client.Accounts(ctx)
	if err != nil || len(accounts) == 0 {
		if azureCLIMode {
			return "", fmt.Errorf("no cached accounts found in the Python Azure CLI's token cache. Sign in with the Python Azure CLI (not this binary) and try again")
		}
		return "", fmt.Errorf("no cached accounts found. Please run 'az login' first")
	}

	logger.Debug("Found %d cached accounts", len(accounts))

	// Use the default subscription's user and tenant, as Python does; the
	// cache can hold other users too.
	tenantID, userName, homeAccountID := activeLogin()
	account, err := selectAccount(accounts, homeAccountID, userName, tenantID)
	if err != nil {
		return "", err
	}

	// Python MSAL passes SSH cert data as form parameters in the token request
	// We replicate this by making a custom token request
	certificate, err := requestSSHCertViaTokenEndpoint(ctx, cacheFile, account, tenantID, scope, certReq, cloudName)
	if err != nil {
		return "", fmt.Errorf("failed to get SSH certificate: %w", err)
	}

	return certificate, nil
}

// requestSSHCertFromAzure calls Azure's certificate signing API
func requestSSHCertFromAzure(ctx context.Context, accessToken string, certReq *sshkeys.CertificateRequest, cloudName string) (string, error) {
	// Azure's certificate signing endpoint - it's a REST API endpoint
	// The scope we requested was for CheckMyAccess/Linux which is the SSH cert service
	var certEndpoint string
	switch strings.ToLower(cloudName) {
	case "azurecloud":
		certEndpoint = "https://pas.windows.net/api/sshcertificate"
	case "azurechinacloud":
		certEndpoint = "https://pas.chinacloudapi.cn/api/sshcertificate"
	case "azureusgovernment":
		certEndpoint = "https://pasff.usgovcloudapi.net/api/sshcertificate"
	default:
		return "", fmt.Errorf("unsupported cloud: %s", cloudName)
	}

	logger.Debug("Requesting SSH certificate from: %s", certEndpoint)

	// Parse the JWK JSON string back to an object
	var jwk map[string]interface{}
	if err := json.Unmarshal([]byte(certReq.ReqCnf), &jwk); err != nil {
		return "", fmt.Errorf("failed to parse JWK: %w", err)
	}

	// Create request with the actual data Azure expects
	reqData := map[string]interface{}{
		"token_type": "ssh-cert",
		"req_cnf":    jwk,
		"key_id":     certReq.KeyID,
	}

	reqBody, err := json.Marshal(reqData)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	logger.Debug("Request body: %s", string(reqBody))

	req, err := http.NewRequestWithContext(ctx, "POST", certEndpoint, strings.NewReader(string(reqBody)))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to make request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	logger.Debug("Certificate response status: %d", resp.StatusCode)
	logger.Debug("Certificate response body: %s", string(respBody))

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("certificate request failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	// Parse response
	var certResp map[string]interface{}
	if err := json.Unmarshal(respBody, &certResp); err != nil {
		// Maybe it's just the certificate as plain text
		cert := string(respBody)
		if strings.Contains(cert, "ssh-rsa-cert-v01@openssh.com") {
			return cert, nil
		}
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Look for certificate in response
	if cert, ok := certResp["certificate"].(string); ok && cert != "" {
		return cert, nil
	}
	if cert, ok := certResp["cert"].(string); ok && cert != "" {
		return cert, nil
	}
	if cert, ok := certResp["signedCert"].(string); ok && cert != "" {
		return cert, nil
	}

	logger.Debug("Certificate response keys: %v", getMapKeys(certResp))
	return "", fmt.Errorf("no certificate found in response")
}

// extractCertFromJWT decodes a JWT and extracts the SSH certificate from the claims
func extractCertFromJWT(jwt string) (string, error) {
	// JWT format: header.payload.signature
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("invalid JWT format: expected 3 parts, got %d", len(parts))
	}

	// Decode the payload (second part)
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("failed to decode JWT payload: %w", err)
	}

	// Parse the JSON payload
	var claims map[string]interface{}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", fmt.Errorf("failed to parse JWT claims: %w", err)
	}

	logger.Debug("JWT claims keys: %v", getMapKeys(claims))

	// Look for SSH certificate in various possible claim names
	possibleKeys := []string{"cert", "certificate", "ssh_cert", "x5c", "cnf"}

	for _, key := range possibleKeys {
		if val, ok := claims[key]; ok {
			// Try as string
			if certStr, ok := val.(string); ok && certStr != "" {
				logger.Debug("Found SSH certificate in claim '%s'", key)
				return certStr, nil
			}

			// Try as array (like x5c)
			if arr, ok := val.([]interface{}); ok && len(arr) > 0 {
				if certStr, ok := arr[0].(string); ok && certStr != "" {
					logger.Debug("Found SSH certificate in claim '%s' array", key)
					return certStr, nil
				}
			}

			// Try as nested object (like cnf.kid or cnf.jkt)
			if obj, ok := val.(map[string]interface{}); ok {
				logger.Debug("Claim '%s' is an object with keys: %v", key, getMapKeys(obj))
				// Check for common sub-keys
				for _, subKey := range []string{"cert", "ssh_cert", "kid", "jkt"} {
					if subVal, ok := obj[subKey].(string); ok && subVal != "" {
						logger.Debug("Found value in claim '%s.%s'", key, subKey)
						// The kid/jkt might be a reference, not the cert itself
						// Continue looking for actual cert
					}
				}
			}
		}
	}

	return "", fmt.Errorf("no SSH certificate found in JWT claims. Available claims: %v", getMapKeys(claims))
}

// getMapKeys returns the keys of a map for debugging
func getMapKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// requestSSHCertificate makes an API call to get the SSH certificate using the access token
func requestSSHCertificate(ctx context.Context, accessToken, scope string, certReq *sshkeys.CertificateRequest) (string, error) {
	// Extract the base URL from the scope
	// scope is like "https://pas.windows.net/CheckMyAccess/Linux/.default"
	// The SSH cert endpoint is the scope without .default
	certURL := strings.TrimSuffix(scope, "/.default")

	logger.Debug("Requesting SSH certificate from: %s", certURL)

	// Azure CLI Python code shows the token with req_cnf is enough
	// We make a simple GET request with the bearer token
	req, err := http.NewRequestWithContext(ctx, "GET", certURL, nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to make request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		logger.Debug("Certificate request failed. Status: %d, Response: %s", resp.StatusCode, string(respBody))
		return "", fmt.Errorf("certificate request failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	// Parse response to extract certificate
	var certResp map[string]interface{}
	if err := json.Unmarshal(respBody, &certResp); err != nil {
		// Maybe the response is directly the certificate
		certStr := string(respBody)
		if strings.HasPrefix(certStr, "ssh-rsa-cert") {
			return certStr, nil
		}
		return "", fmt.Errorf("failed to parse certificate response: %w", err)
	}

	// Look for certificate in response
	if cert, ok := certResp["cert"].(string); ok && cert != "" {
		return cert, nil
	}
	if cert, ok := certResp["certificate"].(string); ok && cert != "" {
		return cert, nil
	}
	if cert, ok := certResp["ssh_cert"].(string); ok && cert != "" {
		return cert, nil
	}

	logger.Debug("Certificate response keys: %v", getMapKeys(certResp))
	return "", fmt.Errorf("no certificate found in response")
}

// findSSHCertInClaims searches for SSH certificate in ID token claims
func findSSHCertInClaims(claims map[string]interface{}) string {
	// Check for 'cnf' (confirmation) claim with SSH cert
	if cnf, ok := claims["cnf"].(map[string]interface{}); ok {
		logger.Debug("Found 'cnf' claim, inspecting...")

		// Check for ssh_cert in cnf
		if sshCert, ok := cnf["ssh_cert"].(string); ok && sshCert != "" {
			return sshCert
		}

		// Check for jkt (JWK thumbprint)
		if jkt, ok := cnf["jkt"].(string); ok {
			logger.Debug("Found jkt in cnf: %s", jkt)
		}

		// Check for kid
		if kid, ok := cnf["kid"].(string); ok {
			logger.Debug("Found kid in cnf: %s", kid)
		}

		// Log all cnf keys
		cnfKeys := make([]string, 0, len(cnf))
		for k := range cnf {
			cnfKeys = append(cnfKeys, k)
		}
		logger.Debug("cnf claim keys: %v", cnfKeys)
	}

	// Check for direct 'ssh_cert' claim
	if sshCert, ok := claims["ssh_cert"].(string); ok && sshCert != "" {
		return sshCert
	}

	// Check for 'x5c' (X.509 certificate chain)
	if x5c, ok := claims["x5c"].([]interface{}); ok && len(x5c) > 0 {
		if cert, ok := x5c[0].(string); ok {
			return cert
		}
	}

	return ""
}

// getIDTokenClaimKeys returns the keys from ID token claims for debugging
func getIDTokenClaimKeys(claims map[string]interface{}) []string {
	keys := make([]string, 0, len(claims))
	for k := range claims {
		keys = append(keys, k)
	}
	return keys
}

// getRefreshTokenFromCache reads the MSAL cache and extracts the refresh token for the account
func getRefreshTokenFromCache(cacheFile string, account public.Account) (string, error) {
	logger.Debug("Reading MSAL cache from: %s", cacheFile)

	// ReadMSALCache decrypts the .bin cache that Windows logins write.
	data, err := config.ReadMSALCache(cacheFile)
	if err != nil {
		return "", fmt.Errorf("failed to read cache file: %w", err)
	}

	// MSAL cache structure
	var cache struct {
		RefreshToken map[string]struct {
			Secret         string `json:"secret"`
			HomeAccountID  string `json:"home_account_id"`
			Environment    string `json:"environment"`
			ClientID       string `json:"client_id"`
			CredentialType string `json:"credential_type"`
		} `json:"RefreshToken"`
	}

	if err := json.Unmarshal(data, &cache); err != nil {
		return "", fmt.Errorf("failed to parse cache file: %w", err)
	}

	logger.Debug("Found %d refresh tokens in cache", len(cache.RefreshToken))

	// Find refresh token matching the account's home_account_id
	accountID := account.HomeAccountID
	for key, rt := range cache.RefreshToken {
		if rt.HomeAccountID == accountID {
			logger.Debug("Found matching refresh token for account: %s", accountID)
			logger.Debug("Refresh token key: %s", key)
			return rt.Secret, nil
		}
	}

	return "", fmt.Errorf("no refresh token found in cache for account %s", accountID)
}

// requestSSHCertViaTokenEndpoint makes a direct HTTP request to Azure's token endpoint
// with SSH certificate data as form parameters. This replicates what Python MSAL does.
func requestSSHCertViaTokenEndpoint(ctx context.Context, cacheFile string, account public.Account, tenantID, scope string, certReq *sshkeys.CertificateRequest, cloudName string) (string, error) {
	logger.Debug("Making custom token request with SSH cert data as form parameters")

	// Get the refresh token from the cache
	refreshToken, err := getRefreshTokenFromCache(cacheFile, account)
	if err != nil {
		return "", fmt.Errorf("failed to get refresh token: %w", err)
	}

	logger.Debug("Successfully extracted refresh token from cache")

	// The subscription's tenant, not /common, which resolves to the home tenant.
	if tenantID == "" {
		tenantID = "organizations"
	}
	tokenEndpoint := "https://login.microsoftonline.com/" + tenantID + "/oauth2/v2.0/token"

	// Build form data with SSH certificate parameters
	formData := url.Values{}
	formData.Set("client_id", "04b07795-8ddb-461a-bbee-02f9e1bf7b46") // Azure CLI client ID
	formData.Set("scope", scope)
	formData.Set("refresh_token", refreshToken)
	formData.Set("grant_type", "refresh_token")

	// Add SSH cert data as form parameters (this is what Python MSAL does)
	formData.Set("token_type", "ssh-cert")
	formData.Set("req_cnf", certReq.ReqCnf) // JWK as JSON string
	formData.Set("key_id", certReq.KeyID)
	// Like MSAL Python: the CP1 capability as claims, and azure-cli's
	// agentic session as client_session.
	if claims := azure.CapabilityClaims(); claims != "" {
		formData.Set("claims", claims)
	}
	if sid := azure.AgenticSessionID(); sid != "" {
		formData.Set("client_session", sid)
	}

	logger.Debug("Token endpoint: %s", tokenEndpoint)
	logger.Debug("Form data keys: %v", formData.Encode()[:min(200, len(formData.Encode()))])

	req, err := http.NewRequestWithContext(ctx, "POST", tokenEndpoint, strings.NewReader(formData.Encode()))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := azure.HTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to make token request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	logger.Debug("Token response status: %d", resp.StatusCode)

	if resp.StatusCode != http.StatusOK {
		logger.Debug("Token response body: %s", string(respBody))
		if needsInteraction(respBody) {
			return "", fmt.Errorf("Conditional Access needs an interactive sign-in to issue the SSH certificate. Run 'az login --tenant %s' and complete any MFA prompt, then try again. Details: %s", tenantID, string(respBody))
		}
		return "", fmt.Errorf("token request failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	// Parse response
	var tokenResp map[string]interface{}
	if err := json.Unmarshal(respBody, &tokenResp); err != nil {
		return "", fmt.Errorf("failed to parse token response: %w", err)
	}

	// The access_token field should contain the SSH certificate
	if accessToken, ok := tokenResp["access_token"].(string); ok && accessToken != "" {
		// Check if it's an SSH certificate
		// SSH certificates in base64 format start with "AAAA" (the base64-encoded certificate header)
		// They contain "ssh-rsa-cert-v01@openssh.com" when decoded, but Azure returns them base64-encoded
		if strings.HasPrefix(accessToken, "AAAA") || strings.Contains(accessToken, "ssh-rsa-cert-v01@openssh.com") {
			logger.Debug("Received SSH certificate from token endpoint!")
			return accessToken, nil
		}
		logger.Debug("Received access token (length: %d) but it's not an SSH certificate", len(accessToken))
		logger.Debug("Token starts with: %s...", accessToken[:min(100, len(accessToken))])
	}

	logger.Debug("Token response keys: %v", getMapKeys(tokenResp))
	return "", fmt.Errorf("no SSH certificate found in token response")
}

// fileCache is a read-only MSAL cache.ExportReplace: in azure-cli mode the
// file is the Python Azure CLI's, which this CLI must never write.
type fileCache struct {
	path string
}

func (f *fileCache) Export(ctx context.Context, m cache.Marshaler, h cache.ExportHints) error {
	return nil
}

func (f *fileCache) Replace(ctx context.Context, u cache.Unmarshaler, h cache.ReplaceHints) error {
	data, err := config.ReadMSALCache(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // Cache doesn't exist yet, that's okay
		}
		return err
	}
	return u.Unmarshal(data)
}

// activeLogin returns the default subscription's tenant and user, and the
// home account ID of our own login (empty in azure-cli mode).
func activeLogin() (tenantID, userName, homeAccountID string) {
	profile, err := config.Load()
	if err != nil {
		return "", "", ""
	}
	if rec := profile.AuthenticationRecord; rec != nil && azure.AuthMode() != azure.AuthModeAzureCLI {
		homeAccountID = rec.HomeAccountID
	}
	for i, s := range profile.Subscriptions {
		if s.IsDefault || i == 0 {
			tenantID, userName = s.TenantID, s.User.Name
		}
		if s.IsDefault {
			break
		}
	}
	return tenantID, userName, homeAccountID
}

// selectAccount picks the cached account for the active login. MSAL lists
// accounts in random order, so taking the first one is not safe.
func selectAccount(accounts []public.Account, homeAccountID, userName, tenantID string) (public.Account, error) {
	if homeAccountID != "" {
		for _, a := range accounts {
			if a.HomeAccountID == homeAccountID {
				return a, nil
			}
		}
	}
	var byName []public.Account
	for _, a := range accounts {
		if userName != "" && strings.EqualFold(a.PreferredUsername, userName) {
			byName = append(byName, a)
		}
	}
	for _, a := range byName {
		if a.Realm == tenantID {
			return a, nil
		}
	}
	if len(byName) > 0 {
		return byName[0], nil
	}
	if homeAccountID == "" && userName == "" && len(accounts) == 1 {
		return accounts[0], nil
	}
	return public.Account{}, fmt.Errorf("no cached sign-in found for %s. Please run 'az login' first", userName)
}

// needsInteraction reports a token error that only an interactive sign-in
// can fix, such as an MFA or compliant-device Conditional Access policy.
func needsInteraction(body []byte) bool {
	var e struct {
		Error      string `json:"error"`
		Suberror   string `json:"suberror"`
		ErrorCodes []int  `json:"error_codes"`
	}
	if json.Unmarshal(body, &e) != nil {
		return false
	}
	if e.Error == "interaction_required" || e.Suberror == "basic_action" || e.Suberror == "additional_action" {
		return true
	}
	for _, c := range e.ErrorCodes {
		switch c {
		case 50076, 50079, 50158, 53000, 53001, 53002, 53003:
			return true
		}
	}
	return false
}
