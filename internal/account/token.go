package account

import (
	"context"
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
	"github.com/cdobbyn/azure-go-cli/pkg/logger"
	"github.com/cdobbyn/azure-go-cli/pkg/output"
	"github.com/spf13/cobra"
)

// TokenResponse matches the Python Azure CLI's get-access-token output
// (profile/custom.py); kubelogin reads it too. Subscription is omitted when
// --tenant is given.
type TokenResponse struct {
	AccessToken  string `json:"accessToken"`
	ExpiresOn    string `json:"expiresOn"`
	ExpiresOnTS  int64  `json:"expires_on"`
	Subscription string `json:"subscription,omitempty"`
	Tenant       string `json:"tenant"`
	TokenType    string `json:"tokenType"`
}

// defaultScope is the Python Azure CLI's ARM scope (the cloud's
// active_directory_resource_id plus /.default).
const defaultScope = "https://management.core.windows.net//.default"

// GetAccessToken retrieves an access token for a specific resource or scope
func GetAccessToken(cmd *cobra.Command, resource string, scopes []string, subscriptionID, tenantID string) error {
	ctx := context.Background()

	if err := checkTenantFlags(subscriptionID, tenantID); err != nil {
		return err
	}

	logger.Debug("get-access-token called")
	logger.Debug("  resource: %s", resource)
	logger.Debug("  scopes: %v", scopes)
	logger.Debug("  subscription: %s", subscriptionID)
	logger.Debug("  tenant: %s", tenantID)

	// The token's tenant is --tenant, else the tenant of --subscription (or
	// of the default subscription), as Python's Profile.get_raw_token does.
	var cred azcore.TokenCredential
	var err error
	if tenantID != "" {
		// Shown as is: the managed identity non-current tenant error is
		// Python's text.
		if cred, err = tenantCredential(tenantID); err != nil {
			return err
		}
	} else {
		// Its errors are Python's get_subscription messages, shown as is.
		var sub config.Subscription
		if cred, sub, err = azure.GetCredentialForSubscription(subscriptionID); err != nil {
			return err
		}
		subscriptionID, tenantID = sub.ID, sub.TenantID
	}

	// Resolve scopes: --scope takes precedence, then --resource, then default ARM
	tokenScopes := scopes
	if len(tokenScopes) == 0 && resource != "" {
		tokenScopes = []string{resource + "/.default"}
	}
	if len(tokenScopes) == 0 {
		tokenScopes = []string{defaultScope}
	}
	logger.Debug("Requesting token with scopes: %v", tokenScopes)

	token, err := cred.GetToken(ctx, policy.TokenRequestOptions{
		Scopes: tokenScopes,
	})
	if err != nil {
		logger.Debug("Failed to get token: %v", err)
		return fmt.Errorf("failed to get token: %w", err)
	}

	return output.PrintJSON(cmd, tokenResponse(token, subscriptionID, tenantID))
}

// tokenResponse builds the output. subscriptionID is "" when --tenant was
// given. expiresOn is local time, like Python's datetime.fromtimestamp.
func tokenResponse(token azcore.AccessToken, subscriptionID, tenantID string) TokenResponse {
	return TokenResponse{
		AccessToken:  token.Token,
		ExpiresOn:    token.ExpiresOn.Local().Format("2006-01-02 15:04:05.000000"),
		ExpiresOnTS:  token.ExpiresOn.Unix(),
		Subscription: subscriptionID,
		Tenant:       tenantID,
		TokenType:    "Bearer",
	}
}

// resourceTypes maps --resource-type to the AzureCloud resource, as the
// Python CLI does through its cloud endpoints.
var resourceTypes = map[string]string{
	"aad-graph": "https://graph.windows.net/",
	"arm":       "https://management.core.windows.net/",
	"batch":     "https://batch.core.windows.net/",
	"data-lake": "https://datalake.azure.net/",
	"media":     "https://rest.media.azure.net",
	"ms-graph":  "https://graph.microsoft.com/",
	"oss-rdbms": "https://ossrdbms-aad.database.windows.net",
}

// resolveResource turns --resource-type into a resource endpoint. Like
// Python, --resource wins when both are given, but --resource-type must
// still be a known type.
func resolveResource(resource, resourceType string) (string, error) {
	if resourceType == "" {
		return resource, nil
	}
	r, ok := resourceTypes[resourceType]
	if !ok {
		return "", fmt.Errorf("invalid --resource-type %q: allowed values: aad-graph, arm, batch, data-lake, media, ms-graph, oss-rdbms", resourceType)
	}
	if resource != "" {
		return resource, nil
	}
	return r, nil
}

func checkTenantFlags(subscriptionID, tenantID string) error {
	if subscriptionID != "" && tenantID != "" {
		return fmt.Errorf("please specify only one of subscription and tenant, not both")
	}
	return nil
}

// tenantCredential builds a credential bound to tenantID; the shared one is bound to the default subscription's tenant.
func tenantCredential(tenantID string) (azcore.TokenCredential, error) {
	profile, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("not authenticated. Please run 'az login' first: %w", err)
	}
	var rec azidentity.AuthenticationRecord
	if profile.AuthenticationRecord != nil {
		rec = *profile.AuthenticationRecord
	}
	return azure.TenantCredential(tenantID, rec)
}
