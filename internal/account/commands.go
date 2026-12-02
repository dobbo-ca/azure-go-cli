package account

import (
	"context"
	"fmt"
	"strings"

	"github.com/cdobbyn/azure-go-cli/internal/account/managementgroup"
	"github.com/cdobbyn/azure-go-cli/internal/lock"
	"github.com/spf13/cobra"
)

func NewAccountCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "account",
		Short: "Manage Azure subscription information",
		Long:  "Commands to manage Azure subscriptions",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List all subscriptions for the logged in account",
		RunE: func(cmd *cobra.Command, args []string) error {
			return List(cmd)
		},
	}

	showCmd := &cobra.Command{
		Use:   "show",
		Short: "Show details of the current/default subscription",
		RunE: func(cmd *cobra.Command, args []string) error {
			return Show(cmd)
		},
	}

	setCmd := &cobra.Command{
		Use:   "set",
		Short: "Set a subscription to be the current active subscription",
		RunE: func(cmd *cobra.Command, args []string) error {
			subscriptionID, _ := cmd.Flags().GetString("subscription")
			return Set(subscriptionID)
		},
	}
	setCmd.Flags().StringP("subscription", "s", "", "Subscription ID or name")
	setCmd.MarkFlagRequired("subscription")

	clearCmd := &cobra.Command{
		Use:   "clear",
		Short: "Clear all subscriptions from the CLI's local cache",
		RunE: func(cmd *cobra.Command, args []string) error {
			return Clear()
		},
	}

	var tokenSubscription string
	getAccessTokenCmd := &cobra.Command{
		Use:   "get-access-token",
		Short: "Get an access token for Azure resources",
		Long:  "Get an AAD token to access Azure resources. This command is used by kubelogin for AKS authentication.",
		RunE: func(cmd *cobra.Command, args []string) error {
			resource, _ := cmd.Flags().GetString("resource")
			resourceType, _ := cmd.Flags().GetString("resource-type")
			resource, err := resolveResource(resource, resourceType)
			if err != nil {
				return err
			}
			scopes, err := scopeArgs(cmd, args)
			if err != nil {
				return err
			}
			tenant, _ := cmd.Flags().GetString("tenant")
			return GetAccessToken(cmd, resource, scopes, tokenSubscription, tenant)
		},
	}
	getAccessTokenCmd.Flags().String("resource", "", "Azure resource endpoint in Microsoft Entra v1.0")
	getAccessTokenCmd.Flags().String("resource-type", "", "Type of well-known resource: aad-graph, arm, batch, data-lake, media, ms-graph, oss-rdbms")
	getAccessTokenCmd.Flags().StringArray("scope", nil, "Space-separated scopes in Microsoft Entra v2.0. Default to Azure Resource Manager")
	// --subscription, -s, --name and -n set one value, so the last one given
	// wins, as with Python's shared argparse dest.
	getAccessTokenCmd.Flags().StringVarP(&tokenSubscription, "subscription", "s", "", "Name or ID of subscription")
	getAccessTokenCmd.Flags().StringVarP(&tokenSubscription, "name", "n", "", "Name or ID of subscription (alias of --subscription)")
	getAccessTokenCmd.Flags().StringP("tenant", "t", "", "Tenant ID for which the token is acquired")

	listLocationsCmd := &cobra.Command{
		Use:   "list-locations",
		Short: "List supported regions for the current subscription",
		RunE: func(cmd *cobra.Command, args []string) error {
			return ListLocations(context.Background(), cmd)
		},
	}

	cmd.AddCommand(listCmd, showCmd, setCmd, clearCmd, getAccessTokenCmd, listLocationsCmd)
	cmd.AddCommand(lock.NewAccountLockCommand(), managementgroup.NewManagementGroupCommand())
	return cmd
}

// scopeArgs returns --scope's values. Python's --scope takes several
// space-separated values (nargs='*'); cobra flags take one, so the rest
// arrive as positional args and are appended here.
func scopeArgs(cmd *cobra.Command, args []string) ([]string, error) {
	scopes, _ := cmd.Flags().GetStringArray("scope")
	if len(args) > 0 && len(scopes) == 0 {
		return nil, fmt.Errorf("unrecognized arguments: %s", strings.Join(args, " "))
	}
	return append(scopes, args...), nil
}
