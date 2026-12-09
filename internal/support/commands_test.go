package support

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/support/armsupport/v2"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// parityRows: command path, then flags with a leading * meaning required.
var parityRows = []struct{ path, flags string }{
	{"services show", "*service-name"},
	{"services problem-classifications list", "*service-name"},
	{"services problem-classifications show", "*service-name *problem-classification-name"},
	{"in-subscription tickets create", "*ticket-name *advanced-diagnostic-consent *description *problem-classification *severity *title start-time require-24-by-7-response secondary-consent enrollment-id technical-resource *contact-country *contact-first-name *contact-last-name *contact-method *contact-language *contact-timezone *contact-email contact-phone-number contact-additional-emails file-workspace quota-change-subtype quota-change-version quota-change-requests no-wait"},
	{"in-subscription tickets update", "*ticket-name advanced-diagnostic-consent severity status secondary-consent contact-country contact-first-name contact-last-name contact-method contact-language contact-timezone contact-email contact-phone-number contact-additional-emails"},
	{"in-subscription tickets list", "filter max-items next-token"},
	{"in-subscription tickets show", "*ticket-name"},
	{"no-subscription tickets create", "*ticket-name *advanced-diagnostic-consent *description *problem-classification *severity *title start-time require-24-by-7-response secondary-consent enrollment-id technical-resource *contact-country *contact-first-name *contact-last-name *contact-method *contact-language *contact-timezone *contact-email contact-phone-number contact-additional-emails file-workspace-name no-wait"},
	{"no-subscription tickets update", "*ticket-name advanced-diagnostic-consent severity status secondary-consent contact-country contact-first-name contact-last-name contact-method contact-language contact-timezone contact-email contact-phone-number contact-additional-emails"},
	{"no-subscription tickets list", "filter max-items next-token"},
	{"no-subscription tickets show", "*ticket-name"},
	{"in-subscription communication create", "*ticket-name *communication-name *communication-subject *communication-body communication-sender no-wait"},
	{"in-subscription communication list", "*ticket-name filter max-items next-token"},
	{"in-subscription communication show", "*ticket-name *communication-name"},
	{"in-subscription chat-transcript list", "*ticket-name max-items next-token"},
	{"in-subscription chat-transcript show", "*ticket-name *chat-transcript-name"},
	{"in-subscription file upload", "*file-workspace-name *file-path"},
	{"in-subscription file list", "*file-workspace-name max-items next-token"},
	{"in-subscription file show", "*file-workspace-name *file-name"},
	{"in-subscription file-workspace create", "*file-workspace-name"},
	{"in-subscription file-workspace show", "*file-workspace-name"},
	{"no-subscription communication create", "*ticket-name *communication-name *communication-subject *communication-body communication-sender no-wait"},
	{"no-subscription communication list", "*ticket-name filter max-items next-token"},
	{"no-subscription communication show", "*ticket-name *communication-name"},
	{"no-subscription chat-transcript list", "*ticket-name max-items next-token"},
	{"no-subscription chat-transcript show", "*ticket-name *chat-transcript-name"},
	{"no-subscription file upload", "*file-workspace-name *file-path"},
	{"no-subscription file list", "*file-workspace-name max-items next-token"},
	{"no-subscription file show", "*file-workspace-name *file-name"},
	{"no-subscription file-workspace create", "*file-workspace-name"},
	{"no-subscription file-workspace show", "*file-workspace-name"},
}

func TestFlagParity(t *testing.T) {
	for _, row := range parityRows {
		cmd, _, err := NewSupportCommand().Find(strings.Fields(row.path))
		require.NoError(t, err, row.path)
		for _, spec := range strings.Fields(row.flags) {
			name, required := strings.TrimPrefix(spec, "*"), strings.HasPrefix(spec, "*")
			f := cmd.Flags().Lookup(name)
			require.NotNil(t, f, "%s --%s", row.path, name)
			require.Equal(t, required, f.Annotations[cobra.BashCompOneRequiredFlag] != nil, "%s --%s", row.path, name)
		}
	}
}

func TestSupportNoSubcommandPrintsHelp(t *testing.T) {
	cmd := NewSupportCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{})
	require.NoError(t, cmd.Execute())
	require.Contains(t, out.String(), "in-subscription")
}

func TestNoSubscriptionCreateHasNoQuotaFlags(t *testing.T) {
	cmd, _, err := NewSupportCommand().Find([]string{"no-subscription", "tickets", "create"})
	require.NoError(t, err)
	require.Nil(t, cmd.Flags().Lookup("quota-change-subtype"))
}

// leaves returns the path of every runnable command under c.
func leaves(c *cobra.Command, path []string) [][]string {
	if !c.HasSubCommands() {
		return [][]string{path}
	}
	var out [][]string
	for _, s := range c.Commands() {
		out = append(out, leaves(s, append(slices.Clone(path), s.Name()))...)
	}
	return out
}

func TestLeavesRejectStrayArgs(t *testing.T) {
	all := leaves(NewSupportCommand(), nil)
	require.Len(t, all, 32)
	for _, path := range all {
		args := append(slices.Clone(path), "stray")
		switch strings.Join(path[1:], " ") {
		case "tickets create":
			args = append(append([]string{path[0]}, createArgs()[1:]...), "stray")
		case "tickets update":
			args = append(slices.Clone(path), "--ticket-name", "t1", "stray")
		}
		f := newFake()
		_, err := runCmd(t, f, args...)
		require.ErrorContains(t, err, "stray", args)
		require.Empty(t, f.calls, args)
	}
}

// The Python output schemas (aaz client_flatten) put the fields of
// "properties" at the top level; only chat transcripts, files and file
// workspaces have systemData.
func TestOutputIsFlattened(t *testing.T) {
	fixNow(t)
	f := newFake()
	sd := &armsupport.SystemData{CreatedBy: ptr("x")}
	f.tickets["t1"] = armsupport.TicketDetails{Name: ptr("t1"), SystemData: sd, Properties: &armsupport.TicketDetailsProperties{Title: ptr("T"), ProblemClassificationID: ptr(pcID)}}
	f.comms["t1"] = []*armsupport.CommunicationDetails{{Name: ptr("c1"), SystemData: sd, Properties: &armsupport.CommunicationDetailsProperties{Subject: ptr("S")}}}
	f.chats["t1"] = []*armsupport.ChatTranscriptDetails{{Name: ptr("ch1"), SystemData: sd, Properties: &armsupport.ChatTranscriptDetailsProperties{StartTime: &time.Time{}}}}
	f.files["ws"] = []*armsupport.FileDetails{{Name: ptr("f1"), SystemData: sd, Properties: &armsupport.FileDetailsProperties{FileSize: ptr[int32](3000000)}}}
	f.workspaces["ws"] = true
	f.services = []*armsupport.Service{{Name: ptr("s1"), SystemData: sd, Properties: &armsupport.ServiceProperties{DisplayName: ptr("S")}}}
	f.problems["s1"] = []*armsupport.ProblemClassification{{Name: ptr("p1"), SystemData: sd, Properties: &armsupport.ProblemClassificationProperties{DisplayName: ptr("P")}}}
	cases := []struct {
		args       string
		key        string
		systemData bool
	}{
		{"in-subscription tickets show --ticket-name t1", "title", false},
		{"in-subscription tickets list --filter x", "title", false},
		{"no-subscription tickets update --ticket-name t1 --severity minimal", "title", false},
		{"in-subscription communication show --ticket-name t1 --communication-name c1", "subject", false},
		{"in-subscription communication list --ticket-name t1", "subject", false},
		{"in-subscription communication create --ticket-name t1 --communication-name c2 --communication-subject S --communication-body B", "subject", false},
		{"in-subscription chat-transcript show --ticket-name t1 --chat-transcript-name ch1", "startTime", true},
		{"no-subscription chat-transcript list --ticket-name t1", "startTime", true},
		{"in-subscription file show --file-workspace-name ws --file-name f1", "fileSize", true},
		{"in-subscription file list --file-workspace-name ws", "fileSize", true},
		{"in-subscription file-workspace show --file-workspace-name ws", "expirationTime", true},
		{"no-subscription file-workspace create --file-workspace-name ws2", "expirationTime", true},
		{"services list", "displayName", false},
		{"services show --service-name s1", "displayName", false},
		{"services problem-classifications list --service-name s1", "displayName", false},
		{"services problem-classifications show --service-name s1 --problem-classification-name p1", "displayName", false},
	}
	for _, c := range cases {
		out, err := runCmd(t, f, strings.Fields(c.args)...)
		require.NoError(t, err, c.args)
		var v any
		require.NoError(t, json.Unmarshal([]byte(out), &v), c.args)
		if list, ok := v.([]any); ok {
			require.NotEmpty(t, list, c.args)
			v = list[0]
		}
		m := v.(map[string]any)
		require.NotContains(t, m, "properties", c.args)
		require.Contains(t, m, c.key, c.args)
		require.Contains(t, m, "name", c.args)
		_, hasSD := m["systemData"]
		require.Equal(t, c.systemData, hasSD, c.args)
	}
	out, err := runCmd(t, f, "in-subscription", "file", "show", "--file-workspace-name", "ws", "--file-name", "f1")
	require.NoError(t, err)
	require.Contains(t, out, `"fileSize": 3000000`)
}
