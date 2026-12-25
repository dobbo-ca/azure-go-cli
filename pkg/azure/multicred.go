package azure

import (
	"fmt"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
)

// GetCredentialWithTenantSupport returns a credential that properly handles multi-tenant scenarios
// This uses the MSAL cache from login to provide silent authentication
func GetCredentialWithTenantSupport() (azcore.TokenCredential, error) {
	profile, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("not authenticated. Please run 'az login' first: %w", err)
	}

	if _, identity := identityAccount(profile); !identity && profile.AuthMode != AuthModeAzureCLI && profile.AuthenticationRecord == nil {
		return nil, fmt.Errorf("no authentication record found. Please run 'az login'")
	}

	// Get the tenant ID from the default subscription
	var tenantID string
	for _, sub := range profile.Subscriptions {
		if sub.IsDefault {
			tenantID = sub.TenantID
			break
		}
	}

	if tenantID == "" && len(profile.Subscriptions) > 0 {
		tenantID = profile.Subscriptions[0].TenantID
	}

	if tenantID == "" {
		return nil, fmt.Errorf("no tenant ID found in subscriptions")
	}

	// Create a tenant-scoped credential for the default subscription's tenant
	// This will use the cached tokens from login - no user interaction
	var authRecord azidentity.AuthenticationRecord
	if profile.AuthenticationRecord != nil {
		authRecord = *profile.AuthenticationRecord
	}
	return TenantCredential(tenantID, authRecord)
}

// GetCredentialForSubscription returns a credential bound to the tenant of a
// subscription, matched case-insensitively by ID or name ("" picks the
// default), and that subscription. Lookup and errors follow the Python Azure
// CLI's Profile.get_subscription.
func GetCredentialForSubscription(subscription string) (azcore.TokenCredential, config.Subscription, error) {
	profile, err := config.Load()
	if err != nil {
		return nil, config.Subscription{}, err
	}
	if len(profile.Subscriptions) == 0 {
		return nil, config.Subscription{}, fmt.Errorf("Please run 'az login' to setup account.")
	}
	sub, err := findSubscription(profile.Subscriptions, subscription)
	if err != nil {
		return nil, config.Subscription{}, err
	}
	if _, identity := identityAccount(profile); !identity && profile.AuthMode != AuthModeAzureCLI && profile.AuthenticationRecord == nil {
		return nil, config.Subscription{}, fmt.Errorf("no authentication record found. Please run 'az login'")
	}
	var authRecord azidentity.AuthenticationRecord
	if profile.AuthenticationRecord != nil {
		authRecord = *profile.AuthenticationRecord
	}
	cred, err := TenantCredential(sub.TenantID, authRecord)
	return cred, sub, err
}

func findSubscription(subs []config.Subscription, subscription string) (config.Subscription, error) {
	var found []config.Subscription
	for _, s := range subs {
		if subscription == "" && s.IsDefault ||
			subscription != "" && (strings.EqualFold(s.ID, subscription) || strings.EqualFold(s.Name, subscription)) {
			found = append(found, s)
		}
	}
	switch {
	case len(found) == 0 && subscription != "":
		return config.Subscription{}, fmt.Errorf("Subscription '%s' not found. Check the spelling and casing and try again.", subscription)
	case len(found) == 0:
		return config.Subscription{}, fmt.Errorf("No subscription found. Run 'az account set' to select a subscription.")
	case len(found) > 1:
		return config.Subscription{}, fmt.Errorf("Multiple subscriptions with the name '%s' found. Specify the subscription ID.", subscription)
	}
	return found[0], nil
}
