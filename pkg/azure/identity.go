package azure

import (
	"context"
	"fmt"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
)

// UserTypeServicePrincipal is user.type for service principal and managed
// identity logins (Python's _SERVICE_PRINCIPAL).
const UserTypeServicePrincipal = "servicePrincipal"

// IsManagedIdentity reports whether u is a managed identity account; Python
// decides on user.name alone (_parse_managed_identity_account).
func IsManagedIdentity(u config.User) bool {
	return u.Name == SystemAssignedIdentity || u.Name == UserAssignedIdentity
}

// identityAccount returns the profile's default account when it is a
// service principal or managed identity login. One login owns the whole
// profile, so every subscription has the same user.
func identityAccount(p *config.Profile) (config.Subscription, bool) {
	if p == nil || len(p.Subscriptions) == 0 {
		return config.Subscription{}, false
	}
	sub := p.Subscriptions[0]
	for _, s := range p.Subscriptions {
		if s.IsDefault {
			sub = s
			break
		}
	}
	return sub, sub.User.Type == UserTypeServicePrincipal
}

// savedIdentityAccount loads the profile and returns its identity account.
func savedIdentityAccount() (config.Subscription, bool) {
	p, err := config.Load()
	if err != nil {
		return config.Subscription{}, false
	}
	return identityAccount(p)
}

// IdentityCredential returns the credential for a service principal or
// managed identity account, for tenant ("" means the account's tenant). It
// follows Python's Profile.get_raw_token and _create_credential.
func IdentityCredential(account config.Subscription, tenant string) (azcore.TokenCredential, error) {
	if tenant == "" {
		tenant = account.TenantID
	}
	if IsManagedIdentity(account.User) {
		if !strings.EqualFold(tenant, account.TenantID) {
			return nil, fmt.Errorf("For managed identity account, getting access token for non-current tenants is not supported. The specified tenant must be the current tenant %s", account.TenantID)
		}
		info := account.User.AssignedIdentityInfo
		if account.User.Name == SystemAssignedIdentity {
			info = MISystemAssigned
		}
		cred, err := ManagedIdentityCredential(info, azcore.ClientOptions{})
		if err != nil {
			return nil, err
		}
		return miCredential{cred: cred, tenant: account.TenantID}, nil
	}
	store, err := DefaultServicePrincipalStore()
	if err != nil {
		return nil, err
	}
	entry, err := store.Load(account.User.Name, tenant)
	if err != nil {
		return nil, err
	}
	return entry.Credential(tenant, azcore.ClientOptions{})
}

// miCredential applies the managed identity tenant check to a request's
// TenantID too (aks get-token --tenant-id), not only to the credential's.
type miCredential struct {
	cred   azcore.TokenCredential
	tenant string
}

func (m miCredential) GetToken(ctx context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	if opts.TenantID != "" && !strings.EqualFold(opts.TenantID, m.tenant) {
		return azcore.AccessToken{}, fmt.Errorf("For managed identity account, getting access token for non-current tenants is not supported. The specified tenant must be the current tenant %s", m.tenant)
	}
	opts.TenantID = ""
	return m.cred.GetToken(ctx, opts)
}

// IdentitySSHCertificate gets an Entra SSH certificate when the saved login
// is a service principal or managed identity; ok is false for a user login.
// It follows Python's Profile.get_msal_token.
func IdentitySSHCertificate(ctx context.Context, scope, reqCnf, keyID string) (cert string, ok bool, err error) {
	account, ok := savedIdentityAccount()
	if !ok {
		return "", false, nil
	}
	if IsManagedIdentity(account.User) {
		return "", true, fmt.Errorf("VM SSH currently doesn't support managed identity.")
	}
	store, err := DefaultServicePrincipalStore()
	if err != nil {
		return "", true, err
	}
	entry, err := store.Load(account.User.Name, account.TenantID)
	if err != nil {
		return "", true, err
	}
	cert, err = entry.SSHCertificate(ctx, account.TenantID, scope, reqCnf, keyID)
	return cert, true, err
}

// discoverIdentitySubscriptions lists the subscriptions of an identity
// account's tenant (Python's refresh_accounts uses find_using_specific_tenant
// for service principals), stamped with the account's user.
func discoverIdentitySubscriptions(ctx context.Context, account config.Subscription) ([]TenantInfo, error) {
	cred, err := IdentityCredential(account, "")
	if err != nil {
		return nil, err
	}
	subs, err := DiscoverTenantSubscriptions(ctx, account.TenantID, cred)
	if err != nil {
		return nil, err
	}
	for i := range subs {
		subs[i].User = account.User
	}
	return []TenantInfo{{TenantID: account.TenantID, Subscriptions: subs}}, nil
}
