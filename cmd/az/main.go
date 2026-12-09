package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/cdobbyn/azure-go-cli/internal/account"
	"github.com/cdobbyn/azure-go-cli/internal/aks"
	"github.com/cdobbyn/azure-go-cli/internal/auth"
	"github.com/cdobbyn/azure-go-cli/internal/dataprotection"
	"github.com/cdobbyn/azure-go-cli/internal/devops"
	"github.com/cdobbyn/azure-go-cli/internal/devops/boards"
	"github.com/cdobbyn/azure-go-cli/internal/devops/pipelines"
	"github.com/cdobbyn/azure-go-cli/internal/devops/repos"
	"github.com/cdobbyn/azure-go-cli/internal/disk"
	"github.com/cdobbyn/azure-go-cli/internal/disk/encryptionset"
	"github.com/cdobbyn/azure-go-cli/internal/feature"
	"github.com/cdobbyn/azure-go-cli/internal/group"
	"github.com/cdobbyn/azure-go-cli/internal/hdinsight"
	"github.com/cdobbyn/azure-go-cli/internal/identity"
	"github.com/cdobbyn/azure-go-cli/internal/keyvault"
	"github.com/cdobbyn/azure-go-cli/internal/lock"
	"github.com/cdobbyn/azure-go-cli/internal/monitor"
	"github.com/cdobbyn/azure-go-cli/internal/network"
	"github.com/cdobbyn/azure-go-cli/internal/pim"
	"github.com/cdobbyn/azure-go-cli/internal/postgres"
	"github.com/cdobbyn/azure-go-cli/internal/provider"
	"github.com/cdobbyn/azure-go-cli/internal/quota"
	"github.com/cdobbyn/azure-go-cli/internal/resource"
	"github.com/cdobbyn/azure-go-cli/internal/role"
	"github.com/cdobbyn/azure-go-cli/internal/sig"
	"github.com/cdobbyn/azure-go-cli/internal/ssh"
	"github.com/cdobbyn/azure-go-cli/internal/storage"
	"github.com/cdobbyn/azure-go-cli/internal/support"
	"github.com/cdobbyn/azure-go-cli/internal/vm"
	"github.com/cdobbyn/azure-go-cli/internal/vmss"
	"github.com/cdobbyn/azure-go-cli/pkg/logger"
	"github.com/spf13/cobra"
)

// Set via ldflags at build time
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

// addVerbosityFlags adds the global logging flags of the Python CLI.
func addVerbosityFlags(root *cobra.Command) {
	root.PersistentFlags().Bool("debug", false, "Enable debug logging")
	root.PersistentFlags().Bool("verbose", false, "Increase logging verbosity. Use --debug for full debug logs")
	root.PersistentFlags().Bool("only-show-errors", false, "Only show errors, suppressing warnings")
}

func setVerbosity(cmd *cobra.Command) error {
	debug, _ := cmd.Flags().GetBool("debug")
	verbose, _ := cmd.Flags().GetBool("verbose")
	onlyErrors, _ := cmd.Flags().GetBool("only-show-errors")
	switch {
	case onlyErrors && (debug || verbose):
		return errors.New("--only-show-errors can't be used together with --debug or --verbose")
	case onlyErrors:
		logger.OnlyShowErrors()
	case debug:
		logger.EnableDebug()
	case verbose:
		logger.EnableVerbose()
	}
	return nil
}

func main() {
	rootCmd := &cobra.Command{
		Use:   "az",
		Short: "Azure CLI implemented in Go",
		Long:  "A lightweight Azure CLI implementation in Go with core authentication and management commands",
		// main prints the error once; don't let cobra print it plus usage too.
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			return setVerbosity(cmd)
		},
	}

	// Add global flags
	addVerbosityFlags(rootCmd)
	rootCmd.PersistentFlags().String("subscription", "", "Subscription ID or name (overrides default)")
	rootCmd.PersistentFlags().StringP("output", "o", "json", "Output format (json, table, tsv, yaml, none)")
	rootCmd.PersistentFlags().String("query", "", "JMESPath query string to filter output")

	// Add version command (required by Terraform azurerm provider)
	// The azurerm provider parses "azure-cli" and enforces a minimum version,
	// so we report a compatible version while exposing our real version separately.
	rootCmd.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Show the version of the Azure CLI",
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Printf(`{"azure-cli": "2.67.0", "azure-cli-go": "%s", "azure-cli-go-commit": "%s", "azure-cli-go-build-date": "%s"}`, version, commit, date)
			fmt.Println()
			return nil
		},
	})

	// Add all domain commands
	rootCmd.AddCommand(
		auth.NewLoginCommand(),
		auth.NewLogoutCommand(),
		account.NewAccountCommand(),
		aks.NewAKSCommand(),
		boards.NewBoardsCommand(),
		dataprotection.NewDataProtectionCommand(),
		devops.NewDevOpsCommand(),
		disk.NewDiskCommand(),
		encryptionset.NewEncryptionSetCommand(),
		feature.NewFeatureCommand(),
		group.NewGroupCommand(),
		hdinsight.NewHDInsightCommand(),
		identity.NewIdentityCommand(),
		lock.NewLockCommand(),
		monitor.NewMonitorCommand(),
		network.NewNetworkCommand(),
		pim.NewPIMCommand(),
		pipelines.NewPipelinesCommand(),
		storage.NewStorageCommand(),
		support.NewSupportCommand(),
		postgres.NewPostgresCommand(),
		provider.NewProviderCommand(),
		keyvault.NewKeyVaultCommand(),
		quota.NewQuotaCommand(),
		repos.NewReposCommand(),
		resource.NewResourceCommand(),
		role.NewRoleCmd(),
		sig.NewSigCommand(),
		ssh.NewSSHCommand(),
		vm.NewVMCommand(),
		vmss.NewVmssCommand(),
	)

	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
