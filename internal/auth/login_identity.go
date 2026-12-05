package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
	"github.com/cdobbyn/azure-go-cli/pkg/logger"
	"golang.org/x/term"
)

// armScope is Python's _arm_scope for AzureCloud.
const armScope = "https://management.core.windows.net//.default"

// checkLoginArgs is Python's quick argument check in profile/custom.py login.
func checkLoginArgs(o LoginOptions) error {
	switch {
	case (o.Password != "" || o.ServicePrincipal || o.Tenant != "") && o.Identity:
		return fmt.Errorf("usage error: '--identity' is not applicable with other arguments")
	case o.Identity && o.Username != "":
		return fmt.Errorf("Passing the managed identity ID with --username is no longer supported. " +
			"Use --client-id, --object-id or --resource-id instead.")
	case (o.Password != "" || o.ServicePrincipal || o.Username != "" || o.Identity) && o.UseDeviceCode:
		return fmt.Errorf("usage error: '--use-device-code' is not applicable with other arguments")
	case o.UseCertSNIssuer && !o.ServicePrincipal:
		return fmt.Errorf("usage error: '--use-sn-issuer' is only applicable with a service principal")
	case o.ServicePrincipal && o.Username == "":
		return fmt.Errorf("usage error: --service-principal --username NAME --password SECRET --tenant TENANT")
	case o.Username != "" && !o.ServicePrincipal && !o.Identity:
		// Python still has a deprecated username/password user login; this
		// CLI signs users in only through the browser, device code or WAM.
		return fmt.Errorf("usage error: --username needs --service-principal; username and password sign-in for users is not supported")
	case (o.Identity || o.ServicePrincipal) && o.UseAzureCLI:
		return fmt.Errorf("usage error: '--use-azure-cli' is not applicable with --service-principal or --identity")
	}
	return nil
}

// readPassword prompts for the service principal secret on a terminal, as
// Python's prompt_pass does; it is a variable for tests.
var readPassword = func() (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", fmt.Errorf("Please specify both username and password in non-interactive mode.")
	}
	fmt.Fprint(os.Stderr, "Password: ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

// identityCredentials are the credential factories; tests replace them.
var (
	newSPCredential = func(e azure.ServicePrincipalEntry) (azcore.TokenCredential, error) {
		return e.Credential("", azcore.ClientOptions{})
	}
	newMICredential = func(info string) (azcore.TokenCredential, error) {
		return azure.ManagedIdentityCredential(info, azcore.ClientOptions{})
	}
	discoverTenantSubs = azure.DiscoverTenantSubscriptions
	getSubscription    = azure.GetSubscription
)

// loginIdentity signs in a service principal (Python's Profile.login with
// is_service_principal) or a managed identity (login_with_managed_identity).
// tenant is the resolved --tenant. It never prompts for a subscription.
func loginIdentity(ctx context.Context, o LoginOptions, tenant string) error {
	previousDefault := previousDefaultSubscription()
	var cred azcore.TokenCredential
	var user config.User
	var err error

	if o.Identity {
		idType, idValue, err := azure.ParseManagedIdentityIDs(o.ClientID, o.ObjectID, o.ResourceID)
		if err != nil {
			return err
		}
		info := azure.AssignedIdentityInfo(idType, idValue)
		if cred, err = newMICredential(info); err != nil {
			return err
		}
		tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{armScope}})
		if err != nil {
			return azure.AADError(err)
		}
		if tenant, err = azure.TenantFromAccessToken(tok.Token); err != nil {
			return err
		}
		user = config.User{Name: azure.SystemAssignedIdentity, Type: azure.UserTypeServicePrincipal, AssignedIdentityInfo: info}
		if idValue != "" {
			user.Name = azure.UserAssignedIdentity
		}
	} else {
		if tenant == "" {
			return fmt.Errorf("usage error: --service-principal --username NAME --password SECRET --tenant TENANT")
		}
		secret := o.Password
		if secret == "" && o.Certificate == "" && o.FederatedToken == "" {
			if secret, err = readPassword(); err != nil {
				return err
			}
		}
		entry := azure.BuildServicePrincipalEntry(tenant, o.Username, secret, o.Certificate, o.UseCertSNIssuer, o.FederatedToken)
		if cred, err = newSPCredential(entry); err != nil {
			return err
		}
		if _, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{armScope}}); err != nil {
			return azure.AADError(err)
		}
		// Only persist the service principal after a successful login.
		store, err := azure.DefaultServicePrincipalStore()
		if err != nil {
			return err
		}
		if err := store.Save(entry); err != nil {
			return fmt.Errorf("failed to save the service principal: %w", err)
		}
		user = config.User{Name: o.Username, Type: azure.UserTypeServicePrincipal, UseCertSNIssuerAuth: o.UseCertSNIssuer}
	}

	// Managed identity ignores --subscription, as Python's
	// login_with_managed_identity does. --skip-subscription-discovery needs
	// --tenant, which --identity rejects.
	skip := o.SkipSubscriptionDiscovery
	subscription := o.Subscription
	if o.Identity {
		subscription = ""
	}
	bare := skip && subscription == ""

	var subs []config.Subscription
	switch {
	case bare:
	case skip:
		if s, err := getSubscription(ctx, tenant, subscription, cred); err == nil {
			subs = []config.Subscription{*s}
		} else {
			logger.Warning("Failed to retrieve subscription %s: %v", subscription, err)
		}
	default:
		if subs, err = discoverTenantSubs(ctx, tenant, cred); err != nil {
			return fmt.Errorf("failed to discover subscriptions: %w", err)
		}
	}

	if len(subs) == 0 {
		switch {
		case o.AllowNoSubscriptions || bare:
			subs = []config.Subscription{tenantLevelAccount(tenant)}
		case o.Identity:
			return fmt.Errorf("No access was configured for the managed identity, hence no subscriptions were found. " +
				"If this is expected, use '--allow-no-subscriptions' to have tenant level access.")
		case skip:
			return fmt.Errorf("The subscription '%s' could not be retrieved for '%s'. "+
				"Ensure the subscription exists and that you have access to it.", subscription, o.Username)
		default:
			return fmt.Errorf("No subscriptions found for %s.", o.Username)
		}
	}

	// Python returns only the --subscription matches when there are any.
	var selected *config.Subscription
	var matched []config.Subscription
	if subscription != "" {
		matched = matchSubscriptions(subs, subscription)
		switch {
		case len(matched) > 0:
			selected = &matched[0]
		case skip:
			logger.Warning("Subscription '%s' not found. Profile has tenant-level account only.", subscription)
		default:
			return fmt.Errorf("Subscription '%s' not found. Check the ID or name and try again.", subscription)
		}
	}
	if selected == nil {
		selected = pickDefaultSubscription(subs, previousDefault)
	}
	selectedID := selected.ID
	for i := range subs {
		subs[i].User = user
		subs[i].IsDefault = subs[i].ID == selectedID
	}
	for i := range matched {
		matched[i].User = user
		matched[i].IsDefault = matched[i].ID == selectedID
	}

	// Replace the previous login only now that the new one works.
	_ = config.Delete()
	if err := config.Save(&config.Profile{Subscriptions: subs}); err != nil {
		return fmt.Errorf("failed to save profile: %w", err)
	}
	if len(matched) > 0 {
		subs = matched
	}
	// Python renames environmentName to cloudName for a service principal,
	// but returns a managed identity's accounts as they are.
	return printLoginSubscriptions(subs, !o.Identity, o.Output)
}

// printLoginSubscriptions prints the account list Python's az login returns,
// through out (the -o/--query aware printer) or as JSON on stdout.
func printLoginSubscriptions(subs []config.Subscription, cloudName bool, out func(any) error) error {
	list := make([]map[string]any, len(subs))
	for i, s := range subs {
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		m := map[string]any{}
		if err := json.Unmarshal(data, &m); err != nil {
			return err
		}
		if cloudName {
			m["cloudName"] = m["environmentName"]
			delete(m, "environmentName")
		}
		if v, ok := m["homeTenantId"]; ok && v == "" {
			delete(m, "homeTenantId")
		}
		list[i] = m
	}
	if out != nil {
		return out(list)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, strings.TrimSpace(string(data)))
	return err
}
