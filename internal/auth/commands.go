package auth

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/cdobbyn/azure-go-cli/pkg/logger"
	"github.com/cdobbyn/azure-go-cli/pkg/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const loginLong = `Log in to Azure.

By default this opens a web browser to sign in. On Windows it signs in with
the WAM broker when it is available (see --broker). Use --use-device-code to
sign in on another device instead. The device code flow is also used when no
browser can open: on Linux with neither DISPLAY nor WAYLAND_DISPLAY set, in
GitHub Codespaces, and in Azure Cloud Shell.

With --tenant, the sign-in goes to that tenant and only its subscriptions are
listed. A tenant domain is resolved to its tenant ID.

When stdin or stdout is not a terminal, no picker is shown: the default is the
--subscription match, else the previous default subscription if it is still
present, else the first Enabled subscription.

With --service-principal, sign in as an app: -u is its client ID, --tenant is
required, and the credential is -p (a client secret), --certificate (a PEM
file with the key and certificate) or --federated-token (an OIDC token, e.g.
from GitHub Actions). The secret is kept in service_principal_entries-go.json
in the config dir (mode 0600) after a token is acquired with it.

With --identity (-i), sign in with the managed identity of the Azure resource
this runs on: system-assigned, or user-assigned with one of --client-id,
--object-id or --resource-id.

Service principal and managed identity logins print the subscriptions as JSON,
as Python's az login does, and never show a picker.`

func NewLoginCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Log in to Azure",
		Long:  loginLong,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Login prints no machine-readable output, so its progress lines go
			// to stdout. On stderr, PowerShell wraps every one of them in a
			// NativeCommandError and a successful login looks like a failure.
			logger.SetOutput(os.Stdout)
			defer useConsole()()

			var o LoginOptions
			var err error
			o.ForceTenantSelection, _ = cmd.Flags().GetBool("tenant-selection")
			o.Subscription, _ = cmd.Flags().GetString("subscription")
			o.Tenant, _ = cmd.Flags().GetString("tenant")
			o.UseAzureCLI, _ = cmd.Flags().GetBool("use-azure-cli")
			o.UseDeviceCode, _ = cmd.Flags().GetBool("use-device-code")
			scopes, _ := cmd.Flags().GetStringSlice("scope")
			o.Scopes, err = scopesWithArgs(scopes, cmd.Flags().Changed("scope"), args)
			if err != nil {
				return err
			}
			o.ClaimsChallenge, _ = cmd.Flags().GetString("claims-challenge")
			o.SkipSubscriptionDiscovery, _ = cmd.Flags().GetBool("skip-subscription-discovery")
			o.AllowNoSubscriptions, _ = cmd.Flags().GetBool("allow-no-subscriptions")
			o.ServicePrincipal, _ = cmd.Flags().GetBool("service-principal")
			o.Username, _ = cmd.Flags().GetString("username")
			o.Password, _ = cmd.Flags().GetString("password")
			o.Certificate, _ = cmd.Flags().GetString("certificate")
			o.UseCertSNIssuer, _ = cmd.Flags().GetBool("use-cert-sn-issuer")
			o.FederatedToken, _ = cmd.Flags().GetString("federated-token")
			o.Identity, _ = cmd.Flags().GetBool("identity")
			o.ClientID, _ = cmd.Flags().GetString("client-id")
			o.ObjectID, _ = cmd.Flags().GetString("object-id")
			o.ResourceID, _ = cmd.Flags().GetString("resource-id")
			brokerFlag, _ := cmd.Flags().GetString("broker")
			brokerMode, err := resolveBrokerMode(brokerFlag, os.Getenv(brokerEnvVar), brokerConfigValue())
			if err != nil {
				return err
			}
			o.BrokerMode = brokerMode
			o.Output = func(v any) error { return output.PrintJSON(cmd, v) }
			return Login(context.Background(), o)
		},
	}

	cmd.Flags().Bool("tenant-selection", false, "Always show tenant selection (useful with many subscriptions)")
	cmd.Flags().StringP("tenant", "t", "", "Tenant ID or domain to sign in to; only its subscriptions are listed")
	// Shadows the root --subscription flag, as Python's login hides the
	// global one and defines its own with -s.
	cmd.Flags().StringP("subscription", "s", "", "Subscription ID or name (case-insensitive) to set as the default. With --skip-subscription-discovery, only this subscription is retrieved (must be a subscription ID)")
	cmd.Flags().Bool("skip-subscription-discovery", false, "Skip the subscription discovery process during login (alias --skip-sub). Requires --tenant. Use with --subscription to fetch a single subscription without listing all")
	cmd.Flags().Bool("allow-no-subscriptions", false, "Support accessing tenants without subscriptions. It's useful to run commands that need only a tenant")
	cmd.Flags().StringSlice("scope", nil, "Used in the /authorize request. It can cover only one static resource. Takes several values, space- or comma-separated")
	cmd.Flags().String("claims-challenge", "", "Base64-encoded claims challenge requested by a resource API in the WWW-Authenticate header")
	cmd.Flags().Bool("use-azure-cli", false, "Borrow tokens from the Python Azure CLI (az) instead of signing in directly - satisfies device-based Conditional Access via its WAM broker on Windows")
	cmd.Flags().String("broker", "", "Windows WAM broker use: auto (WAM, browser retry if it fails), always (WAM only, no browser fallback), never (browser only). Default: auto, or never if "+brokerEnvVar+"=false or [core] enable_broker_on_windows=false in the config file")
	cmd.Flags().Bool("use-device-code", false, "Use device code flow. Also used when no browser can open, e.g. over SSH on Linux, in Codespaces or in Cloud Shell")
	cmd.Flags().StringP("username", "u", "", "User name or service principal client ID")
	cmd.Flags().StringP("password", "p", "", "Service principal secret. Will prompt if not given")
	cmd.Flags().Bool("service-principal", false, "Log in with a service principal")
	cmd.Flags().String("certificate", "", "PEM file with key and public certificate")
	cmd.Flags().Bool("use-cert-sn-issuer", false, "Use Subject Name + Issuer (SN+I) authentication in order to support automatic certificate rolls")
	cmd.Flags().String("federated-token", "", "Federated token that can be used for OIDC token exchange")
	cmd.Flags().BoolP("identity", "i", false, "Log in using managed identity")
	cmd.Flags().String("client-id", "", "Client ID of the user-assigned managed identity")
	cmd.Flags().String("object-id", "", "Object ID of the user-assigned managed identity")
	cmd.Flags().String("resource-id", "", "Resource ID of the user-assigned managed identity")
	cmd.MarkFlagsMutuallyExclusive("use-azure-cli", "use-device-code")
	cmd.MarkFlagsMutuallyExclusive("use-azure-cli", "scope")
	cmd.MarkFlagsMutuallyExclusive("use-azure-cli", "claims-challenge")
	// --skip-sub is Python's short alias of --skip-subscription-discovery.
	cmd.Flags().SetNormalizeFunc(func(f *pflag.FlagSet, name string) pflag.NormalizedName {
		if name == "skip-sub" {
			name = "skip-subscription-discovery"
		}
		return pflag.NormalizedName(name)
	})

	return cmd
}

// scopesWithArgs adds the positional arguments to the --scope values: Python's
// --scope takes several space-separated values (nargs='+'), and login has no
// positional arguments of its own.
func scopesWithArgs(scopes []string, scopeSet bool, args []string) ([]string, error) {
	if len(args) == 0 {
		return scopes, nil
	}
	if !scopeSet {
		return nil, fmt.Errorf("unrecognized arguments: %s", strings.Join(args, " "))
	}
	return append(scopes, args...), nil
}

func NewLogoutCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "logout",
		Aliases: []string{"logoff"},
		Short:   "Log out from Azure",
		Long:    "Clear stored Azure credentials and log out. With --username naming another service principal, only its saved secrets are removed",
		RunE: func(cmd *cobra.Command, args []string) error {
			username, _ := cmd.Flags().GetString("username")
			return Logout(username)
		},
	}
	cmd.Flags().StringP("username", "u", "", "Account user; if missing, logout the current active account")
	return cmd
}
