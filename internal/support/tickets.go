package support

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/support/armsupport/v2"
	"github.com/cdobbyn/azure-go-cli/pkg/logger"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	billingServiceGUID              = "517f2da6-78fd-0498-4e22-ad26996b1dfc"
	quotaServiceGUID                = "06bfd9d3-516b-d5c6-5802-169c800dec89"
	subMgmtServiceGUID              = "f3dc5421-79ef-1efa-41a5-42bf3cbb52c6"
	errInvalidProblemClassification = "Problem classification id is invalid. Please use 'az support services problem-classifications list' to get the most recent set of problem classification ids for your service."
)

var now = time.Now // test seam

const guidPattern = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

var problemClassificationRe = regexp.MustCompile(`^/providers/microsoft\.support/services/(` + guidPattern + `)/problemclassifications/(` + guidPattern + `)$`)

// parseProblemClassificationID splits a problem classification ID into its
// lower-cased service and problem GUIDs.
func parseProblemClassificationID(id string) (service, problem string, ok bool) {
	m := problemClassificationRe.FindStringSubmatch(strings.ToLower(id))
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

func serviceIDFor(service string) string { return "/providers/Microsoft.Support/services/" + service }

// isTechnicalService is true unless the service is billing, quota or subscription management.
func isTechnicalService(service string) bool {
	s := strings.ToLower(service)
	return !strings.Contains(s, billingServiceGUID) && !strings.Contains(s, quotaServiceGUID) && !strings.Contains(s, subMgmtServiceGUID)
}

// defaultListFilter is the list filter used when none is given: the last 7 days.
func defaultListFilter(t time.Time) string {
	return "CreatedDate ge " + t.AddDate(0, 0, -7).Format("2006-01-02")
}

// validateTechnicalResource checks a technical ticket's resource ID against the
// session subscription, with the Python extension's messages.
func validateTechnicalResource(resourceID, sessionSub string) error {
	if resourceID == "" {
		return nil
	}
	base := "Technical resource argument " + resourceID + " is invalid."
	r, err := arm.ParseResourceID(resourceID)
	if err != nil {
		return errors.New(base)
	}
	if _, err := uuid.Parse(r.SubscriptionID); err != nil {
		return errors.New(base + "Subscription id " + r.SubscriptionID + " is invalid.")
	}
	if r.SubscriptionID != sessionSub {
		return errors.New(base + " " + r.SubscriptionID + " does not match with " + sessionSub)
	}
	return nil
}

// createTicket validates the problem classification, makes sure the name is
// free and creates the ticket.
func createTicket(ctx context.Context, c Client, name string, td armsupport.TicketDetails, noWait bool) (armsupport.TicketDetails, error) {
	p := td.Properties
	if p == nil || p.ProblemClassificationID == nil {
		return td, errors.New(errInvalidProblemClassification)
	}
	service, _, ok := parseProblemClassificationID(*p.ProblemClassificationID)
	if !ok {
		return td, errors.New(errInvalidProblemClassification)
	}
	id := serviceIDFor(service)
	p.ServiceID = &id
	if p.ProblemStartTime == nil {
		t := now().UTC().Truncate(time.Second)
		p.ProblemStartTime = &t
	}
	if err := c.CheckName(ctx, name, armsupport.TypeMicrosoftSupportSupportTickets); err != nil {
		return td, err
	}
	return c.CreateTicket(ctx, name, td, noWait)
}

// enumFlag is a string flag that only accepts the listed values, in any case
// as aaz enums do, and stores the listed spelling.
type enumFlag struct {
	val     string
	allowed []string
}

func (e *enumFlag) String() string { return e.val }
func (e *enumFlag) Type() string   { return "string" }
func (e *enumFlag) Set(v string) error {
	for _, a := range e.allowed {
		if strings.EqualFold(a, v) {
			e.val = a
			return nil
		}
	}
	return fmt.Errorf("invalid value %q, allowed values: %s", v, strings.Join(e.allowed, ", "))
}

func addEnum(cmd *cobra.Command, name, usage string, required bool, allowed ...string) {
	cmd.Flags().Var(&enumFlag{allowed: allowed}, name, usage+" Allowed values: "+strings.Join(allowed, ", ")+".")
	if required {
		_ = cmd.MarkFlagRequired(name)
	}
}

func addStr(cmd *cobra.Command, name, usage string, required bool) {
	cmd.Flags().String(name, "", usage)
	if required {
		_ = cmd.MarkFlagRequired(name)
	}
}

func ref[T any](v T) *T { return &v }

func str(cmd *cobra.Command, name string) string { v, _ := cmd.Flags().GetString(name); return v }

// strp returns a pointer to the flag value, or nil when the flag was not given.
func strp(cmd *cobra.Command, name string) *string {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	return ref(str(cmd, name))
}

// addContactFlags adds the --contact-* flags; required for create, optional for update.
func addContactFlags(cmd *cobra.Command, required bool) {
	addStr(cmd, "contact-country", "Country of the contact, ISO 3166-1 alpha-3 code.", required)
	addStr(cmd, "contact-first-name", "First name of the contact.", required)
	addStr(cmd, "contact-last-name", "Last name of the contact.", required)
	addEnum(cmd, "contact-method", "Preferred contact method.", required, "email", "phone")
	addStr(cmd, "contact-language", "Preferred support language, for example en-us.", required)
	addStr(cmd, "contact-timezone", "Preferred time zone, a Windows time zone name.", required)
	addStr(cmd, "contact-email", "Primary email address of the contact.", required)
	addStr(cmd, "contact-phone-number", "Phone number of the contact.", false)
	cmd.Flags().StringArray("contact-additional-emails", nil, "Additional email addresses to copy on correspondence, space-separated.")
}

func addSecondaryConsent(cmd *cobra.Command) {
	cmd.Flags().StringArray("secondary-consent", nil, `Secondary consents, as JSON or aaz shorthand: "[{type:VirtualMachineMemoryDump,user-consent:No}]", @file, or one field per flag: [0].type=VirtualMachineMemoryDump.`)
}

// addListFlags adds Python's pagination flags (help text minus the backticks, which cobra reads as a value name). As in Python, --next-token is
// used only together with --max-items.
func addListFlags(cmd *cobra.Command) {
	cmd.Flags().Int("max-items", 0, "Total number of items to return in the command's output. If the total number of items available is more than the value specified, a token is provided in the command's output. To resume pagination, provide the token value in --next-token argument of a subsequent command.")
	cmd.Flags().String("next-token", "", "Token to specify where to start paginating. This is the token value from a previously truncated response.")
}

// paging reads --max-items and --next-token. A malformed token is an error even
// without --max-items, as Python validates it when parsing arguments.
func paging(cmd *cobra.Command) (int, *pageToken, error) {
	n, _ := cmd.Flags().GetInt("max-items")
	if cmd.Flags().Changed("max-items") && n < 1 {
		return 0, nil, errors.New("--max-items must be at least 1")
	}
	s := str(cmd, "next-token")
	if s == "" {
		return n, nil, nil
	}
	tok, err := decodeToken(s)
	if err != nil {
		return 0, nil, fmt.Errorf("--next-token: %w", err)
	}
	return n, tok, nil
}

// printPage prints a list, then Python's warning with the token for the rest.
func printPage[T any](cmd *cobra.Command, items []*T, next *pageToken, systemData bool) error {
	if err := printFlat(cmd, listOrEmpty(items), systemData); err != nil {
		return err
	}
	if next != nil {
		logger.Notice(cmd.ErrOrStderr(), "WARNING: Token of next page: %s", next.encode())
	}
	return nil
}

func strPtrs(ss []string) []*string {
	out := make([]*string, len(ss))
	for i := range ss {
		out[i] = &ss[i]
	}
	return out
}

// readJSONArg returns s, or the file contents when s starts with "@".
func readJSONArg(s string) ([]byte, error) {
	if strings.HasPrefix(s, "@") {
		return os.ReadFile(s[1:])
	}
	return []byte(s), nil
}

// parseStartTime accepts RFC3339, or "2006-01-02T15:04:05", "2006-01-02 15:04:05"
// or "2006-01-02" in local time, as aaz does, and returns it in UTC.
func parseStartTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid --start-time %q: use RFC3339, 2006-01-02T15:04:05 or 2006-01-02", s)
}

// shorthand parses JSON, or the part of aaz shorthand syntax the extension's
// examples use: [a,b] lists, {key:value} objects, 'quoted' strings and bare
// words. Anything else (null, escapes, spaces in bare words) is an error.
func shorthand(s string) (any, error) {
	var v any
	if json.Unmarshal([]byte(s), &v) == nil {
		return v, nil
	}
	p := shParser{s: s}
	v, err := p.value()
	if err == nil && p.i < len(s) {
		err = p.fail()
	}
	return v, err
}

type shParser struct {
	s string
	i int
}

func (p *shParser) fail() error { return fmt.Errorf("cannot parse %q at character %d", p.s, p.i+1) }

func (p *shParser) eat(c byte) bool {
	if p.i < len(p.s) && p.s[p.i] == c {
		p.i++
		return true
	}
	return false
}

func (p *shParser) value() (any, error) {
	switch {
	case p.eat('['):
		list := []any{}
		for !p.eat(']') {
			if len(list) > 0 {
				if !p.eat(',') {
					return nil, p.fail()
				}
				if p.eat(']') { // trailing comma
					break
				}
			}
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		return list, nil
	case p.eat('{'):
		obj := map[string]any{}
		for !p.eat('}') {
			if len(obj) > 0 {
				if !p.eat(',') {
					return nil, p.fail()
				}
				if p.eat('}') { // trailing comma
					break
				}
			}
			k, err := p.word()
			if err != nil || !p.eat(':') {
				return nil, p.fail()
			}
			if obj[k], err = p.value(); err != nil {
				return nil, err
			}
		}
		return obj, nil
	case p.eat('\''):
		var b strings.Builder
		for {
			n := strings.IndexByte(p.s[p.i:], '\'')
			if n < 0 {
				return nil, p.fail()
			}
			b.WriteString(p.s[p.i : p.i+n])
			p.i += n + 1
			if !p.eat('/') { // '/ is an escaped quote
				return b.String(), nil
			}
			b.WriteByte('\'')
		}
	}
	return p.word()
}

// word reads a bare word up to one of , : ] }.
func (p *shParser) word() (string, error) {
	start := p.i
	for p.i < len(p.s) && !strings.ContainsRune(",:]}", rune(p.s[p.i])) {
		if strings.ContainsRune(" \t\n'\"", rune(p.s[p.i])) {
			return "", p.fail()
		}
		p.i++
	}
	if p.i == start || p.s[start:p.i] == "null" || p.s[start:p.i] == "??" {
		return "", p.fail()
	}
	return p.s[start:p.i], nil
}

// partialRe matches the aaz partial values "[0]=value" and "[0].key=value".
var partialRe = regexp.MustCompile(`^\[([0-9]+)\](?:\.([a-zA-Z0-9_-]+))?=(.*)$`)

// objList builds a list of objects from the values of a repeatable flag, as aaz
// does for a list of objects: a whole list (JSON, shorthand or @file), one
// element "[i]={...}" or one field "[i].key=value". Fields are optional; only
// the given keys are allowed and every value is a string.
func objList(flag string, vals []string, keys ...string) ([]map[string]string, error) {
	if len(vals) == 0 { // pflag reads back a lone "" as no values
		return nil, fmt.Errorf("--%s: argument value cannot be blank", flag)
	}
	var out []map[string]string
	for _, v := range vals {
		m := partialRe.FindStringSubmatch(v)
		if m == nil {
			raw, err := readJSONArg(v)
			if err != nil {
				return nil, err
			}
			x, err := shorthand(string(raw))
			list, ok := x.([]any)
			if err != nil || !ok {
				return nil, fmt.Errorf("--%s: %q is not a list: %v", flag, v, err)
			}
			out = nil
			for _, e := range list {
				o, err := toObj(flag, e)
				if err != nil {
					return nil, err
				}
				out = append(out, o)
			}
			continue
		}
		i, _ := strconv.Atoi(m[1])
		if i > len(out) {
			return nil, fmt.Errorf("--%s: index %d is past the end of the list", flag, i)
		}
		if i == len(out) {
			out = append(out, map[string]string{})
		}
		x, err := shorthand(m[3])
		if m[2] == "" {
			if err != nil {
				return nil, fmt.Errorf("--%s: %w", flag, err)
			}
			if out[i], err = toObj(flag, x); err != nil {
				return nil, err
			}
			continue
		}
		// A field value is taken as is unless it is 'quoted', as for aaz simple types.
		val := m[3]
		if val == "" || val == "null" || val == "??" {
			return nil, fmt.Errorf("--%s: %s cannot be blank or null", flag, v)
		}
		if strings.HasPrefix(val, "'") {
			s, ok := x.(string)
			if err != nil || !ok {
				return nil, fmt.Errorf("--%s: cannot parse %q", flag, val)
			}
			val = s
		}
		out[i][m[2]] = val
	}
	for _, o := range out {
		for k := range o {
			if !slices.Contains(keys, k) {
				return nil, fmt.Errorf("--%s: unknown field %q, allowed: %s", flag, k, strings.Join(keys, ", "))
			}
		}
	}
	return out, nil
}

// toObj converts a parsed shorthand object with string values.
func toObj(flag string, x any) (map[string]string, error) {
	m, ok := x.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("--%s: %v is not an object", flag, x)
	}
	o := map[string]string{}
	for k, v := range m {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("--%s: %s must be a string", flag, k)
		}
		o[k] = s
	}
	return o, nil
}

// parseSecondaryConsent reads --secondary-consent; see objList.
func parseSecondaryConsent(vals []string) ([]*armsupport.SecondaryConsent, error) {
	objs, err := objList("secondary-consent", vals, "type", "user-consent")
	if err != nil {
		return nil, err
	}
	out := make([]*armsupport.SecondaryConsent, 0, len(objs))
	for _, o := range objs {
		c := &armsupport.SecondaryConsent{}
		if t, ok := o["type"]; ok {
			c.Type = &t
		}
		if u, ok := o["user-consent"]; ok {
			e := enumFlag{allowed: []string{"No", "Yes"}}
			if err := e.Set(u); err != nil {
				return nil, fmt.Errorf("--secondary-consent user-consent: %w", err)
			}
			c.UserConsent = ref(armsupport.UserConsent(e.val))
		}
		out = append(out, c)
	}
	return out, nil
}

// parseQuotaRequests reads --quota-change-requests; see objList.
func parseQuotaRequests(vals []string) ([]*armsupport.QuotaChangeRequest, error) {
	objs, err := objList("quota-change-requests", vals, "payload", "region")
	if err != nil {
		return nil, err
	}
	out := make([]*armsupport.QuotaChangeRequest, 0, len(objs))
	for _, o := range objs {
		q := &armsupport.QuotaChangeRequest{}
		if v, ok := o["payload"]; ok {
			q.Payload = &v
		}
		if v, ok := o["region"]; ok {
			q.Region = &v
		}
		out = append(out, q)
	}
	return out, nil
}

// aazBool holds the values an aaz boolean argument accepts, in any case.
var aazBool = map[string]bool{"true": true, "t": true, "yes": true, "y": true, "1": true, "false": false, "f": false, "no": false, "n": false, "0": false}

// bare24x7 is the value pflag gives a bare --require-24-by-7-response, so
// strayArgs can tell it from "=true".
// ponytail: a typed "=True" also reads as bare; use a custom Value if that matters.
const bare24x7 = "True"

// flagUse is one flag occurrence and the number of positional arguments
// pflag had seen before it.
type flagUse struct {
	name, val string
	npos      int
}

// orderedValue logs each Set, so strayArgs knows which flag a positional follows.
type orderedValue struct {
	pflag.Value
	name string
	fs   *pflag.FlagSet
	log  *[]flagUse
}

func (v orderedValue) Set(s string) error {
	*v.log = append(*v.log, flagUse{v.name, s, v.fs.NArg()})
	return v.Value.Set(s)
}

// trackOrder wraps the command's own flags to log their order. Inherited
// global flags (--output, --query, ...) are not logged.
func trackOrder(cmd *cobra.Command) *[]flagUse {
	log := &[]flagUse{}
	fs := cmd.Flags()
	fs.VisitAll(func(fl *pflag.Flag) { fl.Value = orderedValue{fl.Value, fl.Name, fs, log} })
	return log
}

// strayArgs gives the positional arguments pflag leaves behind to the flag
// Python's argparse would: every positional straight after the values of
// --contact-additional-emails to that flag, and one boolean word straight
// after a bare --require-24-by-7-response to that flag. Anything else is an
// error, as in Python. As in aaz, the last --contact-additional-emails wins;
// a "[a,b]" value is expanded.
func strayArgs(cmd *cobra.Command, args []string, uses []flagUse) error {
	f := cmd.Flags()
	lastEmails, last24 := -1, -1
	for i, u := range uses {
		switch u.name {
		case "contact-additional-emails":
			lastEmails = i
		case "require-24-by-7-response":
			last24 = i
		}
	}
	var vals, bad []string
	if lastEmails >= 0 {
		vals = []string{uses[lastEmails].val}
	}
	for k, a := range args {
		o := -1 // the last flag before this positional
		for i, u := range uses {
			if u.npos <= k {
				o = i
			}
		}
		_, isBool := aazBool[strings.ToLower(a)]
		switch {
		case o >= 0 && uses[o].name == "contact-additional-emails":
			if o == lastEmails {
				vals = append(vals, a)
			}
		case o >= 0 && uses[o].name == "require-24-by-7-response" && uses[o].val == bare24x7 && uses[o].npos == k && isBool:
			if o == last24 {
				_ = f.Set("require-24-by-7-response", a)
			}
		default:
			bad = append(bad, a)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("unrecognized arguments: %s", strings.Join(bad, " "))
	}
	if lastEmails < 0 {
		return nil
	}
	var emails []string
	for _, v := range vals {
		if !strings.HasPrefix(v, "[") {
			emails = append(emails, v)
			continue
		}
		x, err := shorthand(v)
		list, ok := x.([]any)
		if err != nil || !ok {
			return fmt.Errorf("--contact-additional-emails: cannot parse %q", v)
		}
		for _, e := range list {
			s, ok := e.(string)
			if !ok {
				return fmt.Errorf("--contact-additional-emails: %v is not a string", e)
			}
			emails = append(emails, s)
		}
	}
	return f.Lookup("contact-additional-emails").Value.(orderedValue).Value.(pflag.SliceValue).Replace(emails)
}

// ticketFromFlags builds the ticket to create from the create flags.
func ticketFromFlags(cmd *cobra.Command, tenantLevel bool) (armsupport.TicketDetails, error) {
	sev := armsupport.SeverityLevel(str(cmd, "severity"))
	method := armsupport.PreferredContactMethod(str(cmd, "contact-method"))
	p := &armsupport.TicketDetailsProperties{
		Title:                     ref(str(cmd, "title")),
		Description:               ref(str(cmd, "description")),
		ProblemClassificationID:   ref(str(cmd, "problem-classification")),
		Severity:                  &sev,
		AdvancedDiagnosticConsent: ref(armsupport.Consent(str(cmd, "advanced-diagnostic-consent"))),
		ContactDetails: &armsupport.ContactProfile{
			Country:                  ref(str(cmd, "contact-country")),
			FirstName:                ref(str(cmd, "contact-first-name")),
			LastName:                 ref(str(cmd, "contact-last-name")),
			PreferredContactMethod:   &method,
			PreferredSupportLanguage: ref(str(cmd, "contact-language")),
			PreferredTimeZone:        ref(str(cmd, "contact-timezone")),
			PrimaryEmailAddress:      ref(str(cmd, "contact-email")),
			PhoneNumber:              strp(cmd, "contact-phone-number"),
		},
		EnrollmentID: strp(cmd, "enrollment-id"),
	}
	if cmd.Flags().Changed("contact-additional-emails") {
		emails, _ := cmd.Flags().GetStringArray("contact-additional-emails")
		p.ContactDetails.AdditionalEmailAddresses = strPtrs(emails)
	}
	if cmd.Flags().Changed("require-24-by-7-response") {
		b, ok := aazBool[strings.ToLower(str(cmd, "require-24-by-7-response"))]
		if !ok {
			return armsupport.TicketDetails{}, fmt.Errorf("invalid --require-24-by-7-response %q: use true or false", str(cmd, "require-24-by-7-response"))
		}
		p.Require24X7Response = &b
	}
	if cmd.Flags().Changed("start-time") {
		t, err := parseStartTime(str(cmd, "start-time"))
		if err != nil {
			return armsupport.TicketDetails{}, err
		}
		p.ProblemStartTime = &t
	}
	if cmd.Flags().Changed("secondary-consent") {
		vals, _ := cmd.Flags().GetStringArray("secondary-consent")
		sc, err := parseSecondaryConsent(vals)
		if err != nil {
			return armsupport.TicketDetails{}, err
		}
		p.SecondaryConsent = sc
	}
	if tenantLevel {
		p.FileWorkspaceName = strp(cmd, "file-workspace-name")
	} else {
		p.FileWorkspaceName = strp(cmd, "file-workspace")
		if cmd.Flags().Changed("quota-change-requests") || cmd.Flags().Changed("quota-change-subtype") || cmd.Flags().Changed("quota-change-version") {
			q := &armsupport.QuotaTicketDetails{QuotaChangeRequestSubType: strp(cmd, "quota-change-subtype"), QuotaChangeRequestVersion: strp(cmd, "quota-change-version")}
			if cmd.Flags().Changed("quota-change-requests") {
				vals, _ := cmd.Flags().GetStringArray("quota-change-requests")
				reqs, err := parseQuotaRequests(vals)
				if err != nil {
					return armsupport.TicketDetails{}, err
				}
				q.QuotaChangeRequests = reqs
			}
			p.QuotaTicketDetails = q
		}
	}
	return armsupport.TicketDetails{Properties: p}, nil
}

// updateFromFlags builds an update from the flags the user actually set.
func updateFromFlags(cmd *cobra.Command) armsupport.UpdateSupportTicket {
	var u armsupport.UpdateSupportTicket
	if cmd.Flags().Changed("advanced-diagnostic-consent") {
		u.AdvancedDiagnosticConsent = ref(armsupport.Consent(str(cmd, "advanced-diagnostic-consent")))
	}
	if cmd.Flags().Changed("severity") {
		u.Severity = ref(armsupport.SeverityLevel(str(cmd, "severity")))
	}
	if cmd.Flags().Changed("status") {
		u.Status = ref(armsupport.Status(str(cmd, "status")))
	}
	var cp armsupport.UpdateContactProfile
	any := false
	for name, set := range map[string]func(){
		"contact-country":      func() { cp.Country = strp(cmd, "contact-country") },
		"contact-first-name":   func() { cp.FirstName = strp(cmd, "contact-first-name") },
		"contact-last-name":    func() { cp.LastName = strp(cmd, "contact-last-name") },
		"contact-language":     func() { cp.PreferredSupportLanguage = strp(cmd, "contact-language") },
		"contact-timezone":     func() { cp.PreferredTimeZone = strp(cmd, "contact-timezone") },
		"contact-email":        func() { cp.PrimaryEmailAddress = strp(cmd, "contact-email") },
		"contact-phone-number": func() { cp.PhoneNumber = strp(cmd, "contact-phone-number") },
		"contact-method": func() {
			cp.PreferredContactMethod = ref(armsupport.PreferredContactMethod(str(cmd, "contact-method")))
		},
		"contact-additional-emails": func() {
			emails, _ := cmd.Flags().GetStringArray("contact-additional-emails")
			cp.AdditionalEmailAddresses = strPtrs(emails)
		},
	} {
		if cmd.Flags().Changed(name) {
			set()
			any = true
		}
	}
	if any {
		u.ContactDetails = &cp
	}
	return u
}

func newTicketsCmd(tenantLevel bool) *cobra.Command {
	var createOrder, updateOrder *[]flagUse
	create := &cobra.Command{
		Use:   "create",
		Short: "Create a support ticket",
		Args:  cobra.ArbitraryArgs, // checked by strayArgs
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := strayArgs(cmd, args, *createOrder); err != nil {
				return err
			}
			td, err := ticketFromFlags(cmd, tenantLevel)
			if err != nil {
				return err
			}
			c, sessionSub, err := commandClientFn(cmd, tenantLevel)
			if err != nil {
				return err
			}
			if resource := str(cmd, "technical-resource"); resource != "" {
				// Like Python: always send it, validate only for technical services.
				if service, _, ok := parseProblemClassificationID(*td.Properties.ProblemClassificationID); ok && isTechnicalService(service) {
					if err := validateTechnicalResource(resource, sessionSub); err != nil {
						return err
					}
				}
				td.Properties.TechnicalTicketDetails = &armsupport.TechnicalTicketDetails{ResourceID: &resource}
			}
			noWait, _ := cmd.Flags().GetBool("no-wait")
			t, err := createTicket(cmd.Context(), c, str(cmd, "ticket-name"), td, noWait)
			if err != nil || noWait {
				return err
			}
			return printFlat(cmd, t, false)
		},
	}
	addStr(create, "ticket-name", "Support ticket name.", true)
	addEnum(create, "advanced-diagnostic-consent", "Consent to collect advanced diagnostic information.", true, "No", "Yes")
	addStr(create, "description", "Detailed description of the issue.", true)
	addStr(create, "problem-classification", "Problem classification ID, from 'az support services problem-classifications list'.", true)
	addEnum(create, "severity", "Severity of the issue.", true, "critical", "highestcriticalimpact", "minimal", "moderate")
	addStr(create, "title", "Title of the support ticket.", true)
	addStr(create, "start-time", "Time the problem started: RFC3339, or 2006-01-02T15:04:05 or 2006-01-02 in local time.", false)
	addStr(create, "require-24-by-7-response", "Indicates if this requires a 24x7 response from Azure: true or false.", false)
	create.Flags().Lookup("require-24-by-7-response").NoOptDefVal = bare24x7
	addSecondaryConsent(create)
	addStr(create, "enrollment-id", "Enrollment ID of the Azure subscription.", false)
	addStr(create, "technical-resource", "Resource ID the technical ticket is about.", false)
	addContactFlags(create, true)
	if tenantLevel {
		addStr(create, "file-workspace-name", "File workspace name.", false)
	} else {
		addStr(create, "file-workspace", "File workspace name.", false)
		addStr(create, "quota-change-subtype", "Quota change request sub type.", false)
		addStr(create, "quota-change-version", "Quota change request version.", false)
		create.Flags().StringArray("quota-change-requests", nil, `Quota change requests, as JSON or aaz shorthand: "[{region:'EastUS',payload:'{...}'}]", @file, or one field per flag: [0].region=WESTUS.`)
	}
	create.Flags().Bool("no-wait", false, "Do not wait for the long-running operation to finish.")
	createOrder = trackOrder(create)

	update := &cobra.Command{
		Use:   "update",
		Short: "Update a support ticket",
		Args:  cobra.ArbitraryArgs, // checked by strayArgs
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := strayArgs(cmd, args, *updateOrder); err != nil {
				return err
			}
			c, _, err := commandClientFn(cmd, tenantLevel)
			if err != nil {
				return err
			}
			u := updateFromFlags(cmd)
			if cmd.Flags().Changed("secondary-consent") {
				vals, _ := cmd.Flags().GetStringArray("secondary-consent")
				if u.SecondaryConsent, err = parseSecondaryConsent(vals); err != nil {
					return err
				}
			}
			t, err := c.UpdateTicket(cmd.Context(), str(cmd, "ticket-name"), u)
			if err != nil {
				return err
			}
			return printFlat(cmd, t, false)
		},
	}
	addStr(update, "ticket-name", "Support ticket name.", true)
	addEnum(update, "advanced-diagnostic-consent", "Consent to collect advanced diagnostic information.", false, "No", "Yes")
	addEnum(update, "severity", "Severity of the issue.", false, "critical", "highestcriticalimpact", "minimal", "moderate")
	addEnum(update, "status", "Status of the ticket.", false, "closed", "open")
	addSecondaryConsent(update)
	addContactFlags(update, false)
	updateOrder = trackOrder(update)

	list := &cobra.Command{
		Use:   "list",
		Short: "List support tickets. With no --filter and no --max-items, lists tickets created in the last 7 days.",
		RunE: func(cmd *cobra.Command, args []string) error {
			max, tok, err := paging(cmd)
			if err != nil {
				return err
			}
			c, _, err := commandClientFn(cmd, tenantLevel)
			if err != nil {
				return err
			}
			filter := str(cmd, "filter")
			if !cmd.Flags().Changed("filter") && !cmd.Flags().Changed("max-items") {
				filter = defaultListFilter(now())
			}
			items, next, err := c.ListTickets(cmd.Context(), filter, max, tok)
			if err != nil {
				return err
			}
			return printPage(cmd, items, next, false)
		},
	}
	addStr(list, "filter", "OData filter, for example \"Status eq 'Open'\" or \"CreatedDate ge 2026-11-01\".", false)
	addListFlags(list)

	show := &cobra.Command{
		Use:   "show",
		Short: "Show a support ticket",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, _, err := commandClientFn(cmd, tenantLevel)
			if err != nil {
				return err
			}
			t, err := c.GetTicket(cmd.Context(), str(cmd, "ticket-name"))
			if err != nil {
				return err
			}
			return printFlat(cmd, t, false)
		},
	}
	addStr(show, "ticket-name", "Support ticket name.", true)

	return group("tickets", "Manage support tickets", create, update, list, show)
}
