package nodepool

import (
	"context"
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/containerservice/armcontainerservice/v6"
	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
	"github.com/spf13/cobra"
)

type addOptions struct {
	clusterName       string
	nodepoolName      string
	resourceGroup     string
	subscription      string
	nodeCount         int32
	vmSize            string
	mode              string
	kubernetesVersion string
	noWait            bool
}

// parseAddFlags reads and validates the flags of `aks nodepool add`.
func parseAddFlags(cmd *cobra.Command) (addOptions, error) {
	var o addOptions
	o.clusterName, _ = cmd.Flags().GetString("cluster-name")
	o.nodepoolName, _ = cmd.Flags().GetString("name")
	o.resourceGroup, _ = cmd.Flags().GetString("resource-group")
	o.subscription, _ = cmd.Flags().GetString("subscription")
	o.nodeCount, _ = cmd.Flags().GetInt32("node-count")
	o.vmSize, _ = cmd.Flags().GetString("node-vm-size")
	o.mode, _ = cmd.Flags().GetString("mode")
	o.kubernetesVersion, _ = cmd.Flags().GetString("kubernetes-version")
	o.noWait, _ = cmd.Flags().GetBool("no-wait")

	if o.mode != string(armcontainerservice.AgentPoolModeSystem) && o.mode != string(armcontainerservice.AgentPoolModeUser) {
		return o, fmt.Errorf("invalid --mode %q: allowed values are System, User", o.mode)
	}
	return o, nil
}

// buildAgentPool builds the PUT body. orchestratorVersion is sent only when requested.
func buildAgentPool(o addOptions) armcontainerservice.AgentPool {
	props := &armcontainerservice.ManagedClusterAgentPoolProfileProperties{
		Count:  &o.nodeCount,
		VMSize: &o.vmSize,
		OSType: azure.GetOSType("Linux"),
		Mode:   azure.GetAgentPoolMode(o.mode),
	}
	if o.kubernetesVersion != "" {
		props.OrchestratorVersion = &o.kubernetesVersion
	}
	return armcontainerservice.AgentPool{Properties: props}
}

func Add(ctx context.Context, o addOptions) error {
	cred, err := azure.GetCredential()
	if err != nil {
		return err
	}

	subscriptionID, err := config.GetSubscription(o.subscription)
	if err != nil {
		return err
	}

	client, err := armcontainerservice.NewAgentPoolsClient(subscriptionID, cred, nil)
	if err != nil {
		return fmt.Errorf("failed to create agent pools client: %w", err)
	}

	// Check if nodepool already exists
	_, err = client.Get(ctx, o.resourceGroup, o.clusterName, o.nodepoolName, nil)
	if err == nil {
		return fmt.Errorf("node pool '%s' already exists in cluster '%s'", o.nodepoolName, o.clusterName)
	}

	fmt.Printf("Creating node pool '%s' in cluster '%s'...\n", o.nodepoolName, o.clusterName)

	// Start the create operation (long-running operation)
	poller, err := client.BeginCreateOrUpdate(ctx, o.resourceGroup, o.clusterName, o.nodepoolName, buildAgentPool(o), nil)
	if err != nil {
		return fmt.Errorf("failed to start node pool create operation: %w", err)
	}

	if o.noWait {
		fmt.Println("Node pool create operation started (running in background)")
		return nil
	}

	fmt.Println("Node pool create operation started. Waiting for completion...")

	// Wait for the operation to complete
	result, err := poller.PollUntilDone(ctx, nil)
	if err != nil {
		return fmt.Errorf("node pool create operation failed: %w", err)
	}

	count := int32(0)
	if result.Properties != nil && result.Properties.Count != nil {
		count = *result.Properties.Count
	}

	fmt.Printf("Successfully created node pool '%s' with %d nodes\n", o.nodepoolName, count)
	return nil
}
