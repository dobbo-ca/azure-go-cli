package auth

import (
	"fmt"

	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
)

func Logout() error {
	// Like Python's Profile.logout, remove the account's service principal
	// secrets before the profile, so a failure leaves the account tracked.
	if user := config.DefaultUserName(); user != "" {
		store, err := azure.DefaultServicePrincipalStore()
		if err != nil {
			return err
		}
		if err := store.Remove(user); err != nil {
			return fmt.Errorf("failed to remove the service principal secret: %w", err)
		}
	}
	if err := config.Delete(); err != nil {
		return err
	}

	fmt.Println("You have successfully logged out.")
	return nil
}
