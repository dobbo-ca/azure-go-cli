package support

import (
	"bytes"
	"encoding/json"

	"github.com/spf13/cobra"

	"github.com/cdobbyn/azure-go-cli/pkg/output"
)

// NewSupportCommand returns the root `az support` command.
func NewSupportCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "support",
		Short:        "Manage Azure support tickets",
		SilenceUsage: true,
		Args:         cobra.NoArgs,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newServicesCmd(), newScopeGroup("in-subscription", false), newScopeGroup("no-subscription", true))
	return cmd
}

// newScopeGroup builds the "in-subscription" or "no-subscription" command group.
func newScopeGroup(use string, tenantLevel bool) *cobra.Command {
	short := "Manage support tickets in a subscription"
	if tenantLevel {
		short = "Manage support tickets without a subscription (tenant level)"
	}
	cmd := &cobra.Command{Use: use, Short: short, SilenceUsage: true}
	cmd.AddCommand(
		newTicketsCmd(tenantLevel),
		newCommunicationCmd(tenantLevel),
		newChatTranscriptCmd(tenantLevel),
		newFileCmd(tenantLevel),
		newFileWorkspaceCmd(tenantLevel),
	)
	return cmd
}

// group makes a parent command with SilenceUsage set, as cobra only honors it
// on the executed leaf. Leaves reject positional arguments unless they set Args.
func group(use, short string, subs ...*cobra.Command) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, SilenceUsage: true}
	for _, s := range subs {
		s.SilenceUsage = true
		if s.Args == nil && s.Runnable() {
			s.Args = cobra.NoArgs
		}
	}
	cmd.AddCommand(subs...)
	return cmd
}

// listOrEmpty makes a nil list print as [] rather than null.
func listOrEmpty[T any](items []*T) []*T {
	if items == nil {
		return []*T{}
	}
	return items
}

// printFlat prints v (an object or a list of them) as the Python aaz commands
// do with client_flatten: the keys of "properties" move to the top level.
// systemData is kept only where the Python output schema has it (chat
// transcripts, files and file workspaces).
func printFlat(cmd *cobra.Command, v any, systemData bool) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var x any
	if err := d.Decode(&x); err != nil {
		return err
	}
	items, ok := x.([]any)
	if !ok {
		items = []any{x}
	}
	for _, it := range items {
		m, _ := it.(map[string]any)
		props, _ := m["properties"].(map[string]any)
		delete(m, "properties")
		for k, pv := range props {
			m[k] = pv
		}
		if !systemData {
			delete(m, "systemData")
		}
	}
	return output.PrintJSON(cmd, x)
}
