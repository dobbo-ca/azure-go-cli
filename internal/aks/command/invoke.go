package command

import (
	"context"
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v6"
	"github.com/cdobbyn/azure-go-cli/internal/aks/credplugin"
	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
	"github.com/cdobbyn/azure-go-cli/pkg/output"
	"github.com/spf13/cobra"
)

// aadClusterToken returns the AKS server-app token that runCommand needs on a
// managed-AAD cluster (as the Python az CLI does), or nil for other clusters.
func aadClusterToken(ctx context.Context, cred azcore.TokenCredential, mc armcontainerservice.ManagedCluster) (*string, error) {
	if mc.Properties == nil || mc.Properties.AADProfile == nil ||
		mc.Properties.AADProfile.Managed == nil || !*mc.Properties.AADProfile.Managed {
		return nil, nil
	}
	tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{
		Scopes: []string{credplugin.AKSServerIDDefault + "/.default"},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get AAD token for the cluster: %w", err)
	}
	return to.Ptr(tok.Token), nil
}

func Invoke(ctx context.Context, cmd *cobra.Command, name, resourceGroup, command string, noWait bool) error {
	cred, err := azure.GetCredential()
	if err != nil {
		return err
	}

	subscription, _ := cmd.Flags().GetString("subscription")
	subscriptionID, err := config.GetSubscription(subscription)
	if err != nil {
		return err
	}

	client, err := armcontainerservice.NewManagedClustersClient(subscriptionID, cred, nil)
	if err != nil {
		return fmt.Errorf("failed to create managed clusters client: %w", err)
	}

	mc, err := client.Get(ctx, resourceGroup, name, nil)
	if err != nil {
		return fmt.Errorf("failed to get cluster: %w", err)
	}
	clusterToken, err := aadClusterToken(ctx, cred, mc.ManagedCluster)
	if err != nil {
		return err
	}

	req := armcontainerservice.RunCommandRequest{
		Command:      to.Ptr(command),
		ClusterToken: clusterToken,
	}

	fmt.Printf("Running command against cluster '%s'...\n", name)
	poller, err := client.BeginRunCommand(ctx, resourceGroup, name, req, nil)
	if err != nil {
		return fmt.Errorf("failed to begin run command: %w", err)
	}

	if noWait {
		return output.PrintJSON(cmd, map[string]string{"status": "run command started"})
	}

	resp, err := poller.PollUntilDone(ctx, nil)
	if err != nil {
		return fmt.Errorf("run command failed: %w", err)
	}

	return output.PrintJSON(cmd, resp.RunCommandResult)
}
