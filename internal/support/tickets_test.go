package support

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/support/armsupport/v2"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

const (
	svcGUID = "11111111-2222-3333-4444-555555555555"
	pcGUID  = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	pcID    = "/providers/Microsoft.Support/services/" + svcGUID + "/problemClassifications/" + pcGUID
)

func ptr[T any](v T) *T { return &v }

func fixNow(t *testing.T) time.Time {
	t.Helper()
	fixed := time.Date(2026, 11, 24, 10, 30, 15, 999, time.UTC)
	old := now
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = old })
	return fixed.Truncate(time.Second)
}

func newTicket() armsupport.TicketDetails {
	return armsupport.TicketDetails{Properties: &armsupport.TicketDetailsProperties{ProblemClassificationID: ptr(pcID)}}
}

func TestParseProblemClassificationID(t *testing.T) {
	svc, pc, ok := parseProblemClassificationID("/providers/Microsoft.Support/services/" + "11111111-2222-3333-4444-55555555AAAA" + "/problemClassifications/" + pcGUID)
	require.True(t, ok)
	require.Equal(t, "11111111-2222-3333-4444-55555555aaaa", svc)
	require.Equal(t, pcGUID, pc)
	_, _, ok = parseProblemClassificationID("/providers/Microsoft.Support/services/x/problemClassifications/y")
	require.False(t, ok)
}

func TestIsTechnicalService(t *testing.T) {
	require.False(t, isTechnicalService(billingServiceGUID))
	require.False(t, isTechnicalService(quotaServiceGUID))
	require.False(t, isTechnicalService(subMgmtServiceGUID))
	require.True(t, isTechnicalService(svcGUID))
}

func TestDefaultListFilter(t *testing.T) {
	require.Equal(t, "CreatedDate ge 2026-11-17", defaultListFilter(time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)))
}

func TestValidateTechnicalResource(t *testing.T) {
	sub := "11111111-1111-1111-1111-111111111111"
	other := "22222222-2222-2222-2222-222222222222"
	vm := func(s string) string {
		return "/subscriptions/" + s + "/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm1"
	}
	require.NoError(t, validateTechnicalResource("", sub))
	require.EqualError(t, validateTechnicalResource("bad", sub), "Technical resource argument bad is invalid.")
	require.EqualError(t, validateTechnicalResource(vm(other), sub), "Technical resource argument "+vm(other)+" is invalid. "+other+" does not match with "+sub)
	require.EqualError(t, validateTechnicalResource(vm("notaguid"), sub), "Technical resource argument "+vm("notaguid")+" is invalid.Subscription id notaguid is invalid.")
	require.NoError(t, validateTechnicalResource(vm(sub), sub))
}

// Python creates no file workspace: it checks the ticket name and sends the
// ticket, with fileWorkspaceName only when given.
func TestCreateTicketOrder(t *testing.T) {
	fixed := fixNow(t)
	f := newFake()
	_, err := createTicket(context.Background(), f, "abc-1", newTicket(), false)
	require.NoError(t, err)
	require.Equal(t, []string{"CheckName:abc-1", "CreateTicket:abc-1"}, f.calls)
	require.Equal(t, []armsupport.Type{armsupport.TypeMicrosoftSupportSupportTickets}, f.checkTypes)
	p := f.tickets["abc-1"].Properties
	require.Equal(t, "/providers/Microsoft.Support/services/"+svcGUID, *p.ServiceID)
	require.Nil(t, p.FileWorkspaceName)
	require.Equal(t, fixed, *p.ProblemStartTime)
}

func TestCreateTicketKeepsGivenWorkspace(t *testing.T) {
	fixNow(t)
	f := newFake()
	td := newTicket()
	td.Properties.FileWorkspaceName = ptr("ws1")
	_, err := createTicket(context.Background(), f, "abc-1", td, false)
	require.NoError(t, err)
	require.Equal(t, []string{"CheckName:abc-1", "CreateTicket:abc-1"}, f.calls)
	require.Equal(t, "ws1", *f.tickets["abc-1"].Properties.FileWorkspaceName)
}

func TestCreateTicketNameTakenStopsEarly(t *testing.T) {
	fixNow(t)
	f := newFake()
	f.takenNames["abc-1"] = true
	_, err := createTicket(context.Background(), f, "abc-1", newTicket(), false)
	require.EqualError(t, err, "Name taken")
	require.Equal(t, []string{"CheckName:abc-1"}, f.calls)
}

func TestCreateTicketInvalidPC(t *testing.T) {
	f := newFake()
	td := armsupport.TicketDetails{Properties: &armsupport.TicketDetailsProperties{ProblemClassificationID: ptr("nope")}}
	_, err := createTicket(context.Background(), f, "abc-1", td, false)
	require.EqualError(t, err, errInvalidProblemClassification)
	require.Empty(t, f.calls)
}

// runCmd runs `az support <args>` against fake and returns stdout.
func runCmd(t *testing.T, fake *fakeClient, args ...string) (string, error) {
	t.Helper()
	old := commandClientFn
	commandClientFn = func(_ *cobra.Command, tenantLevel bool) (Client, string, error) {
		return fake, "sub1", nil
	}
	t.Cleanup(func() { commandClientFn = old })
	cmd := NewSupportCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func createArgs(extra ...string) []string {
	return append([]string{"in-subscription", "tickets", "create",
		"--ticket-name", "t1", "--advanced-diagnostic-consent", "Yes", "--description", "d",
		"--problem-classification", pcID, "--severity", "moderate", "--title", "T",
		"--contact-country", "CAN", "--contact-first-name", "A", "--contact-last-name", "B",
		"--contact-method", "email", "--contact-language", "en-us",
		"--contact-timezone", "Pacific Standard Time", "--contact-email", "a@x"}, extra...)
}

func TestTicketsCreateBuildsDetails(t *testing.T) {
	fixNow(t)
	f := newFake()
	_, err := runCmd(t, f, createArgs("--require-24-by-7-response", "--contact-additional-emails", "a@x", "b@y", "--start-time", "2026-11-20")...)
	require.NoError(t, err)
	p := f.tickets["t1"].Properties
	require.Equal(t, "T", *p.Title)
	require.Equal(t, "d", *p.Description)
	require.Equal(t, armsupport.SeverityLevelModerate, *p.Severity)
	require.Equal(t, armsupport.ConsentYes, *p.AdvancedDiagnosticConsent)
	cd := p.ContactDetails
	require.Equal(t, "CAN", *cd.Country)
	require.Equal(t, armsupport.PreferredContactMethodEmail, *cd.PreferredContactMethod)
	require.Equal(t, "Pacific Standard Time", *cd.PreferredTimeZone)
	require.Equal(t, "en-us", *cd.PreferredSupportLanguage)
	require.Equal(t, []*string{ptr("a@x"), ptr("b@y")}, cd.AdditionalEmailAddresses)
	require.True(t, *p.Require24X7Response)
	require.Equal(t, time.Date(2026, 11, 20, 0, 0, 0, 0, time.Local).UTC(), *p.ProblemStartTime)
}

func TestTicketsCreateTechnicalResourceMismatch(t *testing.T) {
	fixNow(t)
	f := newFake()
	res := "/subscriptions/99999999-9999-9999-9999-999999999999/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm"
	_, err := runCmd(t, f, createArgs("--technical-resource", res)...)
	require.ErrorContains(t, err, "does not match with sub1")
	require.Empty(t, f.calls)
}

func TestTicketsCreateNonTechnicalSendsResourceUnvalidated(t *testing.T) {
	fixNow(t)
	f := newFake()
	res := "/subscriptions/99999999-9999-9999-9999-999999999999/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm"
	billing := "/providers/Microsoft.Support/services/" + billingServiceGUID + "/problemClassifications/" + pcGUID
	args := append(createArgs("--technical-resource", res), "--problem-classification", billing)
	_, err := runCmd(t, f, args...)
	require.NoError(t, err)
	require.Equal(t, res, *f.tickets["t1"].Properties.TechnicalTicketDetails.ResourceID)
}

func TestSupportRejectsPositionalArgs(t *testing.T) {
	_, err := runCmd(t, newFake(), "tickts")
	require.ErrorContains(t, err, "unknown command")
}

func TestTicketsCreateQuotaFlags(t *testing.T) {
	fixNow(t)
	f := newFake()
	_, err := runCmd(t, f, createArgs("--quota-change-requests", `[{"payload":"{}","region":"eastus"}]`)...)
	require.NoError(t, err)
	require.Equal(t, "eastus", *f.tickets["t1"].Properties.QuotaTicketDetails.QuotaChangeRequests[0].Region)
}

func TestTicketsCreateRejectsBadEnum(t *testing.T) {
	_, err := runCmd(t, newFake(), createArgs("--severity", "urgent")...)
	require.ErrorContains(t, err, "allowed values")
}

// Python does not require a phone number for critical severity or the phone method.
func TestTicketsCreateNoPhoneNeeded(t *testing.T) {
	fixNow(t)
	f := newFake()
	_, err := runCmd(t, f, createArgs("--severity", "critical", "--contact-method", "phone")...)
	require.NoError(t, err)
	require.Nil(t, f.tickets["t1"].Properties.ContactDetails.PhoneNumber)
}

func TestTicketsListDefaultFilter(t *testing.T) {
	fixNow(t)
	f := newFake()
	_, err := runCmd(t, f, "in-subscription", "tickets", "list")
	require.NoError(t, err)
	require.Equal(t, "CreatedDate ge 2026-11-17", f.lastFilter)
	_, err = runCmd(t, f, "in-subscription", "tickets", "list", "--filter", "Status eq 'Open'")
	require.NoError(t, err)
	require.Equal(t, "Status eq 'Open'", f.lastFilter)
	_, err = runCmd(t, f, "in-subscription", "tickets", "list", "--max-items", "0")
	require.ErrorContains(t, err, "at least 1")
	_, err = runCmd(t, f, "in-subscription", "tickets", "list", "--max-items", "5")
	require.NoError(t, err)
	require.Equal(t, "", f.lastFilter)
	for _, n := range []string{"a", "b", "c"} {
		f.tickets[n] = newTicket()
	}
	out, err := runCmd(t, f, "no-subscription", "tickets", "list", "--max-items", "2")
	require.NoError(t, err)
	var got []any
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	require.Len(t, got, 2)
}

func TestTicketsUpdateOnlyChanged(t *testing.T) {
	cmd, _, err := NewSupportCommand().Find([]string{"in-subscription", "tickets", "update"})
	require.NoError(t, err)
	require.NoError(t, cmd.ParseFlags([]string{"--ticket-name", "t1", "--status", "closed"}))
	u := updateFromFlags(cmd)
	require.Equal(t, armsupport.StatusClosed, *u.Status)
	require.Nil(t, u.ContactDetails)
	require.Nil(t, u.Severity)
	require.NoError(t, cmd.ParseFlags([]string{"--contact-first-name", "Z"}))
	require.Equal(t, "Z", *updateFromFlags(cmd).ContactDetails.FirstName)
}

func TestParseStartTime(t *testing.T) {
	for _, s := range []string{"2026-11-20T01:02:03Z", "2026-11-20T01:02:03", "2026-11-20"} {
		_, err := parseStartTime(s)
		require.NoError(t, err, s)
	}
	_, err := parseStartTime("yesterday")
	require.Error(t, err)
	// As aaz: no zone means local time.
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	time.Local = time.FixedZone("PST", -8*3600)
	for s, want := range map[string]string{"2026-11-20": "2026-11-20T08:00:00Z", "2026-11-20T10:00:00": "2026-11-20T18:00:00Z",
		"2026-11-20 10:00:00": "2026-11-20T18:00:00Z", "2026-11-20T10:00:00Z": "2026-11-20T10:00:00Z"} {
		got, err := parseStartTime(s)
		require.NoError(t, err, s)
		require.Equal(t, want, got.Format(time.RFC3339), s)
	}
}

func TestParseSecondaryConsent(t *testing.T) {
	got, err := parseSecondaryConsent([]string{`[{"type":"x","user-consent":"Yes"}]`})
	require.NoError(t, err)
	require.Len(t, got, 1)
	_, err = parseSecondaryConsent([]string{`[{"user-consent":"maybe"}]`})
	require.Error(t, err)
}

// body is the JSON the SDK sends for v.
func body(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	return m
}

// noSub turns in-subscription args into no-subscription ones.
func noSub(args []string) []string { return append([]string{"no-subscription"}, args[1:]...) }

func TestTicketsCreateSendsWorkspaceOnlyWhenGiven(t *testing.T) {
	cases := []struct {
		args []string
		want any
	}{
		{createArgs(), nil},
		{createArgs("--file-workspace", "ws1"), "ws1"},
		{noSub(createArgs()), nil},
		{noSub(createArgs("--file-workspace-name", "ws1")), "ws1"},
	}
	for _, c := range cases {
		fixNow(t)
		f := newFake()
		_, err := runCmd(t, f, c.args...)
		require.NoError(t, err, c.args)
		require.Equal(t, []string{"CheckName:t1", "CreateTicket:t1"}, f.calls, c.args)
		require.Equal(t, c.want, body(t, f.tickets["t1"])["properties"].(map[string]any)["fileWorkspaceName"], c.args)
	}
}

func TestCreateNoWait(t *testing.T) {
	comm := []string{"communication", "create", "--ticket-name", "t1", "--communication-name", "c1", "--communication-subject", "S", "--communication-body", "B", "--no-wait"}
	cases := []struct {
		args []string
		sent string
	}{
		{createArgs("--no-wait"), "CreateTicket:t1"},
		{noSub(createArgs("--no-wait")), "CreateTicket:t1"},
		{append([]string{"in-subscription"}, comm...), "CreateCommunication:t1/c1"},
		{append([]string{"no-subscription"}, comm...), "CreateCommunication:t1/c1"},
	}
	for _, c := range cases {
		fixNow(t)
		f := newFake()
		out, err := runCmd(t, f, c.args...)
		require.NoError(t, err, c.args)
		require.True(t, f.noWait, c.args)
		require.Contains(t, f.calls, c.sent, c.args)
		require.Empty(t, out, c.args)
	}
}

// The forms come from the extension's examples (in_subscription/tickets/_create.py
// and _update.py), as the shell passes them on.
func TestListOfObjectFlags(t *testing.T) {
	scSent := func(f *fakeClient) any {
		return body(t, f.tickets["t1"])["properties"].(map[string]any)["secondaryConsent"]
	}
	scUpdate := func(f *fakeClient) any { return body(t, f.updates[0])["secondaryConsent"] }
	quotaSent := func(f *fakeClient) any {
		return body(t, f.tickets["t1"])["properties"].(map[string]any)["quotaTicketDetails"].(map[string]any)["quotaChangeRequests"]
	}
	update := func(extra ...string) []string {
		return append([]string{"in-subscription", "tickets", "update", "--ticket-name", "t1"}, extra...)
	}
	vmDump := `[{"type":"VirtualMachineMemoryDump","userConsent":"No"}]`
	cases := []struct {
		name string
		args []string
		sent func(*fakeClient) any
		want string // JSON; "" = an error
	}{
		{"create shorthand", createArgs("--secondary-consent", "[{type:VirtualMachineMemoryDump,user-consent:No}]"), scSent, vmDump},
		{"update shorthand", update("--secondary-consent", "[{type:VirtualMachineMemoryDump,user-consent:No}]"), scUpdate, vmDump},
		{"update indexed fields", update("--secondary-consent", "[0].type=VirtualMachineMemoryDump", "--secondary-consent", "[0].user-consent=No"), scUpdate, vmDump},
		{"update indexed element", update("--secondary-consent", "[0]={type:VirtualMachineMemoryDump,user-consent:No}"), scUpdate, vmDump},
		{"no-subscription update", noSub(update("--secondary-consent", "[{type:VirtualMachineMemoryDump,user-consent:No}]")), scUpdate, vmDump},
		{"json", update("--secondary-consent", `[{"type":"VirtualMachineMemoryDump","user-consent":"No"}]`), scUpdate, vmDump},
		{"optional fields, any case", update("--secondary-consent", "[{type:A},{user-consent:yes}]"), scUpdate, `[{"type":"A"},{"userConsent":"Yes"}]`},
		{"quota quoted payload", createArgs("--quota-change-version", "1.0", "--quota-change-subtype", "DTUs", "--quota-change-requests", "[{region:'EastUS',payload:'{ServerName:testserver,NewLimit:54000}'}]"), quotaSent,
			`[{"region":"EastUS","payload":"{ServerName:testserver,NewLimit:54000}"}]`},
		{"quota indexed fields", createArgs("--quota-change-requests", "[0].region=WESTUS", "--quota-change-requests", "[0].payload={AccountName: test, NewLimit: 102, Type: Pools}"), quotaSent,
			`[{"region":"WESTUS","payload":"{AccountName: test, NewLimit: 102, Type: Pools}"}]`},
		{"quota json", createArgs("--quota-change-requests", `[{"payload":"{}","region":"eastus"}]`), quotaSent, `[{"region":"eastus","payload":"{}"}]`},
		{"space in bare word", update("--secondary-consent", "[{type:a b}]"), nil, ""},
		{"unterminated quote", update("--secondary-consent", "[{type:'a}]"), nil, ""},
		{"not a list", update("--secondary-consent", "{type:a}"), nil, ""},
		{"unknown field", update("--secondary-consent", "[{kind:a}]"), nil, ""},
		{"index gap", update("--secondary-consent", "[1].type=a"), nil, ""},
		{"bad enum", update("--secondary-consent", "[0].user-consent=maybe"), nil, ""},
		{"null", update("--secondary-consent", "[{type:null}]"), nil, ""},
		{"null field", update("--secondary-consent", "[0].type=null"), nil, ""},
		{"help field", update("--secondary-consent", "[0].type=??"), nil, ""},
		{"help value", update("--secondary-consent", "[{type:??}]"), nil, ""},
		{"blank field", update("--secondary-consent", "[0].type="), nil, ""},
		{"blank list", update("--secondary-consent", ""), nil, ""},
		{"trailing commas", update("--secondary-consent", "[{type:A,},]"), scUpdate, `[{"type":"A"}]`},
		{"escaped quote", update("--secondary-consent", "[{type:'it'/s'}]"), scUpdate, `[{"type":"it's"}]`},
	}
	for _, c := range cases {
		fixNow(t)
		f := newFake()
		_, err := runCmd(t, f, c.args...)
		if c.want == "" {
			require.Error(t, err, c.name)
			require.Empty(t, f.calls, c.name)
			continue
		}
		require.NoError(t, err, c.name)
		got, err := json.Marshal(c.sent(f))
		require.NoError(t, err)
		require.JSONEq(t, c.want, string(got), c.name)
	}
}

func TestTicketsCreateContactAnd24x7Forms(t *testing.T) {
	cases := []struct {
		name          string
		args          []string
		emails, r24x7 any // nil = key not sent
	}{
		{"neither", createArgs(), nil, nil},
		{"space separated", createArgs("--contact-additional-emails", "a@x", "b@y"), []any{"a@x", "b@y"}, nil},
		{"shorthand list", createArgs("--contact-additional-emails", "[a@x,b@y]"), []any{"a@x", "b@y"}, nil},
		{"comma is one value", createArgs("--contact-additional-emails", "a@x,b@y"), []any{"a@x,b@y"}, nil},
		{"bare 24x7", createArgs("--require-24-by-7-response"), nil, true},
		{"24x7 false", createArgs("--require-24-by-7-response", "false"), nil, false},
		{"24x7 =false", createArgs("--require-24-by-7-response=false"), nil, false},
		{"24x7 no, then emails", createArgs("--require-24-by-7-response", "no", "--contact-additional-emails", "a@x", "b@y"), []any{"a@x", "b@y"}, false},
		{"no-subscription", noSub(createArgs("--require-24-by-7-response", "false", "--contact-additional-emails", "a@x", "b@y")), []any{"a@x", "b@y"}, false},
	}
	for _, c := range cases {
		fixNow(t)
		f := newFake()
		_, err := runCmd(t, f, c.args...)
		require.NoError(t, err, c.name)
		p := body(t, f.tickets["t1"])["properties"].(map[string]any)
		require.Equal(t, c.emails, p["contactDetails"].(map[string]any)["additionalEmailAddresses"], c.name)
		require.Equal(t, c.r24x7, p["require24X7Response"], c.name)
	}
}

// As argparse, positionals belong only straight after the flag that takes them.
func TestTicketsStrayArgsPosition(t *testing.T) {
	for _, args := range [][]string{
		{"--title", "Server", "down", "--contact-additional-emails", "ops@x"},
		{"--contact-additional-emails", "a@x", "--severity", "minimal", "stray@x"},
		{"--require-24-by-7-response=true", "no"},
		{"--require-24-by-7-response", "no", "yes"},
	} {
		f := newFake()
		_, err := runCmd(t, f, createArgs(args...)...)
		require.ErrorContains(t, err, "unrecognized arguments", args)
		require.Empty(t, f.calls, args)
	}
	f := newFake()
	_, err := runCmd(t, f, "in-subscription", "tickets", "update", "--ticket-name", "t1", "stray@x", "--contact-additional-emails", "a@x")
	require.ErrorContains(t, err, "unrecognized arguments: stray@x")
	// The last occurrence wins, as in aaz.
	_, err = runCmd(t, f, "in-subscription", "tickets", "update", "--ticket-name", "t1", "--contact-additional-emails", "a@x", "c@x", "--contact-additional-emails", "b@y")
	require.NoError(t, err)
	require.Equal(t, []any{"b@y"}, body(t, f.updates[0])["contactDetails"].(map[string]any)["additionalEmailAddresses"])
}

func TestTicketsUpdateSpaceSeparatedEmails(t *testing.T) {
	f := newFake()
	_, err := runCmd(t, f, "in-subscription", "tickets", "update", "--ticket-name", "t1", "--contact-additional-emails", "a@x", "b@y")
	require.NoError(t, err)
	require.Equal(t, []any{"a@x", "b@y"}, body(t, f.updates[0])["contactDetails"].(map[string]any)["additionalEmailAddresses"])
}

func TestEnumsIgnoreCase(t *testing.T) {
	fixNow(t)
	f := newFake()
	_, err := runCmd(t, f, createArgs("--severity", "Minimal", "--advanced-diagnostic-consent", "yes", "--contact-method", "EMAIL")...)
	require.NoError(t, err)
	p := body(t, f.tickets["t1"])["properties"].(map[string]any)
	require.Equal(t, "minimal", p["severity"])
	require.Equal(t, "Yes", p["advancedDiagnosticConsent"])
	require.Equal(t, "email", p["contactDetails"].(map[string]any)["preferredContactMethod"])
	_, err = runCmd(t, f, "in-subscription", "tickets", "update", "--ticket-name", "t1", "--status", "Closed")
	require.NoError(t, err)
	require.Equal(t, "closed", body(t, f.updates[0])["status"])
}
