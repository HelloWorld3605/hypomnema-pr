package clientcli

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

func inboxSettings(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.GetInboxTriageSettingsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("reading inbox triage settings: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("reading inbox triage settings", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		printInboxSettings(e, *resp.JSON200)
	})
}

func printInboxSettings(e *env, s openapi.InboxTriageSettings) {
	e.printf("per_run: %d\n", s.PerRun)
	e.printf("print_bytes: %d\n", s.PrintBytes)
	e.printf("first_look_back_minutes: %d\n", s.FirstLookBackMinutes)
	e.printf("owner_names: %s\n", strings.Join(s.OwnerNames, ", "))
	e.printf("no_reply: %s\n", strings.Join(s.NoReply, ", "))
	e.printf("gmail_query: %s\n", s.GmailQuery)
	e.printf("list_headers: %s\n", strings.Join(s.ListHeaders, ", "))
	e.printf("per_source: %d\n", s.PerSource)
	e.printf("lark_chats: %d\n", s.LarkChats)
	e.printf("lark_messages: %d\n", s.LarkMessages)
	e.printf("drop_lark_apps: %t\n", s.DropLarkApps)
	e.printf("lark_idle_stop: %d\n", s.LarkIdleStop)
	e.printf("lark_search_pages: %d\n", s.LarkSearchPages)
	e.printf("scan_messages: %d\n", s.ScanMessages)
	e.printf("triage_decisions: %t\n", s.TriageDecisions)
}

func inboxSettingsSetFlags(fs *flag.FlagSet) {
	fs.Int("first-look-back-minutes", 0, "minutes to look back when a source is read for the first time (1-10080)")
	fs.String("owner-names", "", "comma-separated regex patterns of the owner's names (empty clears)")
	fs.String("no-reply", "", "comma-separated regex patterns of no-reply senders (empty clears)")
	fs.String("gmail-query", "", "Gmail search filter query")
	fs.String("list-headers", "", "comma-separated Gmail headers treated as lists/newsletters (empty clears)")
	fs.Int("per-source", 0, "maximum new mails scanned per run (1-5000)")
	fs.Int("lark-chats", 0, "maximum Lark chats read per run (1-5000)")
	fs.Int("lark-messages", 0, "maximum Lark messages read per run (1-50000)")
	fs.Bool("drop-lark-apps", true, "skip Lark app/bot messages outside bot chats")
	fs.Int("lark-idle-stop", 0, "stop scanning Lark chats after this many idle chats in a row (1-500)")
	fs.Int("lark-search-pages", 0, "maximum Lark message search pages per run (1-200)")
	fs.Int("scan-messages", 0, "maximum Zalo/WhatsApp/Telegram messages scanned per run (1-50000)")
	fs.Int("print-bytes", 0, "maximum bytes printed by the pre-check (1000-16000)")
	fs.Int("per-run", 0, "maximum conversations handed to the Bot per run (1-100)")
	fs.Bool("triage-decisions", false, "ask the decision model before waking the Bot")
	jsonFlag(fs)
}

func splitCSV(v string) []string {
	v = strings.TrimSpace(v)
	if v == "" {
		return []string{}
	}

	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}

	return out
}

func inboxSettingsSet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	curResp, err := e.api.GetInboxTriageSettingsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("reading inbox triage settings: %w", err)
	}

	if curResp.JSON200 == nil {
		return apiError("reading inbox triage settings", curResp.StatusCode(), curResp.JSONDefault)
	}

	cur := *curResp.JSON200
	body := openapi.InboxTriageSettingsInput{
		FirstLookBackMinutes: cur.FirstLookBackMinutes,
		NoReply:              cur.NoReply,
		GmailQuery:           cur.GmailQuery,
		ListHeaders:          cur.ListHeaders,
		PerSource:            cur.PerSource,
		LarkChats:            cur.LarkChats,
		LarkMessages:         cur.LarkMessages,
		DropLarkApps:         cur.DropLarkApps,
		LarkIdleStop:         cur.LarkIdleStop,
		LarkSearchPages:      cur.LarkSearchPages,
		ScanMessages:         cur.ScanMessages,
		PrintBytes:           cur.PrintBytes,
		PerRun:               cur.PerRun,
		OwnerNames:           cur.OwnerNames,
		TriageDecisions:      cur.TriageDecisions,
	}

	changed := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "first-look-back-minutes":
			body.FirstLookBackMinutes = number(fs, f.Name)
			changed = true
		case "owner-names":
			body.OwnerNames = splitCSV(str(fs, f.Name))
			changed = true
		case "no-reply":
			body.NoReply = splitCSV(str(fs, f.Name))
			changed = true
		case "gmail-query":
			body.GmailQuery = str(fs, f.Name)
			changed = true
		case "list-headers":
			body.ListHeaders = splitCSV(str(fs, f.Name))
			changed = true
		case "per-source":
			body.PerSource = number(fs, f.Name)
			changed = true
		case "lark-chats":
			body.LarkChats = number(fs, f.Name)
			changed = true
		case "lark-messages":
			body.LarkMessages = number(fs, f.Name)
			changed = true
		case "drop-lark-apps":
			body.DropLarkApps = boolean(fs, f.Name)
			changed = true
		case "lark-idle-stop":
			body.LarkIdleStop = number(fs, f.Name)
			changed = true
		case "lark-search-pages":
			body.LarkSearchPages = number(fs, f.Name)
			changed = true
		case "scan-messages":
			body.ScanMessages = number(fs, f.Name)
			changed = true
		case "print-bytes":
			body.PrintBytes = number(fs, f.Name)
			changed = true
		case "per-run":
			body.PerRun = number(fs, f.Name)
			changed = true
		case "triage-decisions":
			body.TriageDecisions = boolean(fs, f.Name)
			changed = true
		}
	})

	if !changed {
		return fmt.Errorf("%w: set at least one flag", ErrUsage)
	}

	resp, err := e.api.SetInboxTriageSettingsWithResponse(ctx, body)
	if err != nil {
		return fmt.Errorf("saving inbox triage settings: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("saving inbox triage settings", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		printInboxSettings(e, *resp.JSON200)
	})
}

func inboxSettingsMigrate(ctx context.Context, e *env, fs *flag.FlagSet) error {
	body := openapi.InboxTriageMigrate{}
	if b := str(fs, "bot"); b != "" {
		id, err := botIDOf(ctx, e, b)
		if err != nil {
			return err
		}

		body.Bot = &id
	}

	resp, err := e.api.MigrateInboxTriageFiltersWithResponse(ctx, body)
	if err != nil {
		return fmt.Errorf("migrating inbox triage filters: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("migrating inbox triage filters", resp.StatusCode(), resp.JSONDefault)
	}

	m := *resp.JSON200

	return e.print(fs, m, func() {
		e.printf("imported settings: %d (%s)\n", len(m.Imported), strings.Join(m.Imported, ", "))
		if len(m.UnknownKeys) > 0 {
			e.printf("unknown keys: %s\n", strings.Join(m.UnknownKeys, ", "))
		}

		e.printf("state imported: %t\n", m.StateImported)
		e.printf("dropChats moved: %d, kept: %d, unknown: %d\n",
			len(m.DropChats.Moved), len(m.DropChats.Kept), len(m.DropChats.Unknown))
	})
}

func inboxSettingsCommands() []command {
	return []command{
		{
			name:    "inbox settings",
			summary: "show the owner's filter settings for the secretary triage pre-check (owner)",
			flags:   jsonFlag,
			run:     inboxSettings,
		},
		{
			name:    "inbox settings set",
			summary: "update the owner's filter settings for the secretary triage pre-check (owner)",
			flags:   inboxSettingsSetFlags,
			run:     inboxSettingsSet,
		},
		{
			name:    "inbox settings migrate",
			summary: "migrate a Bot's thu-ky/filters.json and thu-ky/new-messages.json into the control plane once (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("bot", "", "the Bot whose folder holds thu-ky/filters.json, by name or id (default the main Bot)")
				jsonFlag(fs)
			},
			run: inboxSettingsMigrate,
		},
	}
}
