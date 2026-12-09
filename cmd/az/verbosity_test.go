package main

import (
	"bytes"
	"testing"

	"github.com/cdobbyn/azure-go-cli/pkg/logger"
	"github.com/spf13/cobra"
)

func TestVerbosityFlags(t *testing.T) {
	prev := logger.Output
	t.Cleanup(func() { logger.SetOutput(prev); logger.Reset() })

	for _, tc := range []struct {
		args    []string
		shown   bool // a warning shows
		info    bool // an info message shows
		wantErr bool
	}{
		{args: nil, shown: true},
		{args: []string{"--verbose"}, shown: true, info: true},
		{args: []string{"--debug"}, shown: true, info: true},
		{args: []string{"--only-show-errors"}, shown: false},
		{args: []string{"--only-show-errors", "--verbose"}, shown: true, wantErr: true},
		{args: []string{"--only-show-errors", "--debug"}, shown: true, wantErr: true},
	} {
		var buf bytes.Buffer
		logger.SetOutput(&buf)
		logger.Reset()

		root := &cobra.Command{
			Use:               "az",
			SilenceErrors:     true,
			SilenceUsage:      true,
			PersistentPreRunE: func(cmd *cobra.Command, _ []string) error { return setVerbosity(cmd) },
			Run:               func(*cobra.Command, []string) {},
		}
		addVerbosityFlags(root)
		root.SetArgs(append([]string{}, tc.args...))

		if err := root.Execute(); (err != nil) != tc.wantErr {
			t.Fatalf("%v: err = %v, want error %v", tc.args, err, tc.wantErr)
		}
		logger.Warn("w")
		logger.Notice(&buf, "n")
		if got := buf.Len() > 0; got != tc.shown {
			t.Errorf("%v: warnings shown = %v, want %v", tc.args, got, tc.shown)
		}
		buf.Reset()
		logger.Info("i")
		if got := buf.Len() > 0; got != tc.info {
			t.Errorf("%v: info shown = %v, want %v", tc.args, got, tc.info)
		}
	}
}
