package feature

import (
  "context"
  "fmt"
  "os"

  "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armfeatures"
  "github.com/cdobbyn/azure-go-cli/pkg/azure"
  "github.com/cdobbyn/azure-go-cli/pkg/config"
  "github.com/cdobbyn/azure-go-cli/pkg/logger"
  "github.com/cdobbyn/azure-go-cli/pkg/output"
  "github.com/spf13/cobra"
)

func Register(ctx context.Context, cmd *cobra.Command, provider, featureName string) error {
  cred, err := azure.GetCredential()
  if err != nil {
    return err
  }

  subscriptionID, err := config.GetDefaultSubscription()
  if err != nil {
    return err
  }

  client, err := armfeatures.NewClient(subscriptionID, cred, nil)
  if err != nil {
    return fmt.Errorf("failed to create features client: %w", err)
  }

  logger.Notice(os.Stdout, "Registering feature '%s' for provider '%s'...", featureName, provider)

  feature, err := client.Register(ctx, provider, featureName, nil)
  if err != nil {
    return fmt.Errorf("failed to register feature: %w", err)
  }

  if feature.Properties != nil && feature.Properties.State != nil {
    state := *feature.Properties.State
    logger.Notice(os.Stdout, "Feature registration initiated. State: %s", state)

    if state != "Registered" && !logger.Quiet() {
      fmt.Println("\nNote: Feature registration may take several minutes.")
      fmt.Printf("Check status with: az feat show --provider %s --name %s\n",
        provider, featureName)
    }
  }

  return output.PrintJSON(cmd, feature)
}
