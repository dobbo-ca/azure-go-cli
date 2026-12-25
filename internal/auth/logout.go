package auth

import (
	"fmt"
	"strings"

	"github.com/cdobbyn/azure-go-cli/pkg/azure"
	"github.com/cdobbyn/azure-go-cli/pkg/config"
)

// Logout signs out username, or the current account when it is "". Like
// Python's Profile.logout, a service principal's saved secrets go first, so
// a failure leaves the account tracked. The profile holds one login, so
// naming another account only removes that service principal's secrets.
func Logout(username string) error {
	current, isSP := currentAccount()
	other := username != "" && !strings.EqualFold(username, current)
	if other || isSP {
		if username == "" {
			username = current
		}
		store, err := azure.DefaultServicePrincipalStore()
		if err != nil {
			return err
		}
		if err := store.Remove(username); err != nil {
			return fmt.Errorf("failed to remove the service principal secret: %w", err)
		}
	}
	if other {
		return nil
	}
	if err := config.Delete(); err != nil {
		return err
	}

	fmt.Println("You have successfully logged out.")
	return nil
}

// currentAccount returns the default account's user name, and whether it is
// a service principal with saved secrets (not a managed identity).
func currentAccount() (string, bool) {
	p, err := config.Load()
	if err != nil || len(p.Subscriptions) == 0 {
		return "", false
	}
	u := p.Subscriptions[0].User
	for _, s := range p.Subscriptions {
		if s.IsDefault {
			u = s.User
		}
	}
	return u.Name, u.Type == azure.UserTypeServicePrincipal && !azure.IsManagedIdentity(u)
}
