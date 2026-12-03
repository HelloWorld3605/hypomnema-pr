package alerting

import (
	"context"
	"fmt"
	"strings"
	"text/template"
	"time"
)

// Destination is where findings are told: Robusta's SinkBase (core/sinks/sink_base.py:62), which writes a finding
// (write_finding) when it accepts it by its match (accepts, :185).
type Destination interface {
	// Name names the destination in the logs.
	Name() string
	// Match is the labels a finding must carry, each with its value, to be told here; none matches every finding.
	Match() map[string]string
	// Send tells one notice.
	Send(ctx context.Context, n Notice) error
}

// matches says whether labels carry every label of match with its value: Robusta matches a dict of labels as a
// subset (core/reporting/base.py:182-186, `expression.items() <= value.items()`).
func matches(match, labels map[string]string) bool {
	for k, v := range match {
		if got, ok := labels[k]; !ok || got != v {
			return false
		}
	}

	return true
}

// Owner sends the owner a card through a Bot's Lark Channels: channels.Channels.TellOwner, as a node out of disk is
// told (internal/controlplane/diskalert.go).
type Owner interface {
	TellOwner(ctx context.Context, bot, chatID, title, text string)
}

// OwnerCard tells the owner a finding as a card through a Bot's Channels (decision 9 of #1757: "ban đầu báo tôi",
// owner, 2026-12-02). Its text is a template over the finding; no model writes it.
type OwnerCard struct {
	owner Owner
	bot   string
	match map[string]string
}

// NewOwnerCard returns the destination that tells the owner through bot's Channels the findings match holds.
func NewOwnerCard(owner Owner, bot string, match map[string]string) *OwnerCard {
	return &OwnerCard{owner: owner, bot: bot, match: match}
}

// Name names the destination.
func (c *OwnerCard) Name() string { return "owner-card" }

// Match is the labels the findings told here carry.
func (c *OwnerCard) Match() map[string]string { return c.match }

// Send sends the card. TellOwner logs what it could not send and returns nothing, so neither does Send.
func (c *OwnerCard) Send(ctx context.Context, n Notice) error {
	title, text, err := card(n)
	if err != nil {
		return err
	}

	// No chat is named: the card is the only place the owner is told, so every Channel of the Bot sends it.
	c.owner.TellOwner(ctx, c.bot, "", title, text)

	return nil
}

var cardTitle = map[NoticeKind]string{
	NoticeFiring:    "%s: %s",
	NoticeEscalated: "Now %s: %s",
	NoticeRepeat:    "Still %s: %s",
	NoticeResolved:  "Resolved (was %s): %s",
}

var cardText = template.Must(template.New("card").Funcs(template.FuncMap{
	"at":       func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
	"markdown": markdown,
}).Parse(`**{{.Severity}}** · {{.Source}} · {{.Rule}}
Subject: {{.Subject}}
{{if eq .Status "resolved"}}From {{at .StartsAt}} to {{at .EndsAt}}{{else}}Since {{at .StartsAt}}{{end}}
{{- range .Blocks}}

{{markdown .}}
{{- end}}
{{- if .Labels}}

Labels:{{range $k, $v := .Labels}} {{$k}}={{$v}}{{end}}
{{- end}}`))

// markdown is a block in Markdown: its text, a table, a link, or a file's name (a card carries no file).
func markdown(b Block) string {
	switch b.Kind {
	case BlockText:
		return b.Text
	case BlockTable:
		lines := []string{row(b.Headers), "|" + strings.Repeat(" --- |", len(b.Headers))}
		for _, r := range b.Rows {
			lines = append(lines, row(r))
		}

		return strings.Join(lines, "\n")
	case BlockLink:
		name := b.Name
		if name == "" {
			name = b.URL
		}

		return "[" + name + "](" + b.URL + ")"
	case BlockFile:
		return "File: " + b.Name
	default:
		return ""
	}
}

func row(cells []string) string {
	var b strings.Builder

	b.WriteString("|")

	for _, c := range cells {
		b.WriteString(" " + strings.NewReplacer("|", `\|`, "\n", " ").Replace(c) + " |")
	}

	return b.String()
}

// card is a notice's card: its title and Markdown text.
func card(n Notice) (title, text string, err error) {
	format, ok := cardTitle[n.Kind]
	if !ok {
		return "", "", fmt.Errorf("alerting: no card for a %q notice", n.Kind)
	}

	var b strings.Builder
	if err := cardText.Execute(&b, n.Finding); err != nil {
		return "", "", fmt.Errorf("alerting: writing the card: %w", err)
	}

	return fmt.Sprintf(format, severityWord(n.Finding.Severity), n.Finding.Title), b.String(), nil
}

func severityWord(s Severity) string {
	switch s {
	case SeverityCritical:
		return "Critical"
	case SeverityWarning:
		return "Warning"
	default:
		return "Info"
	}
}
