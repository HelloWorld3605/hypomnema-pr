package awscost

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
)

// The rules of the source's findings.
const (
	// RuleRise is a service whose daily cost stayed above its baseline.
	RuleRise = "daily-rise"
	// RuleNewService is a service with a cost that had none in the baseline.
	RuleNewService = "new-service"
	// RuleReadFailed is a read that failed: the stored costs are the last data, marked stale.
	RuleReadFailed = "read-failed"
)

const (
	// baselineDays is the days a service's baseline averages (cost-guardian's baseline_days of 14,
	// config/schema.py:131).
	baselineDays = 14
	// riseDays is how many days running a rise must hold (Versus, aws-finops-agent.md:76).
	riseDays = 3
	// minMonthlyRise is what a rise must add a month to fire (Versus's default, aws-finops-agent.md:76; owner,
	// 2026-12-03).
	minMonthlyRise = 100.0
	// newServiceMinimum is the cost on its first day for which a new service fires (cost-guardian's
	// new_service_minimum of $1, config/schema.py:124).
	newServiceMinimum = 1.0
	// daysPerMonth turns a daily amount into a monthly one.
	daysPerMonth = 30
)

// usageTypes are the record types of what a service was used for, at the rate it was used. Every other record type
// (a fee, a recurring fee charged on the first of the month, tax, a discount) is kept as a row of its own, named
// with its type, and never fires: Versus keeps credits, refunds and fees on their own rows and never alerts on a
// one-time charge (aws-finops-agent.md:327-328). The types are AWS's line item types (Data Exports user guide,
// lineItem/LineItemType).
var usageTypes = map[string]bool{"Usage": true, "DiscountedUsage": true, "SavingsPlanCoveredUsage": true}

// ownRow is the name of a stored row that is not usage: its record type, then the service.
var ownRow = regexp.MustCompile(`^[A-Za-z]+: `)

// storedService is how a group of a service and a record type is stored.
func storedService(service, recordType string) string {
	if usageTypes[recordType] {
		return service
	}

	return recordType + ": " + service
}

// evaluate finds, over an account's stored costs, the services whose daily cost rose and stayed up and the new
// ones, on the last day stored. Each rule needs every day it looks at stored: a day with no row is missing, and
// missing is never zero (Versus, aws-finops-agent.md:193), so a rule without its days finds nothing, as Versus's
// increase detection shows "Learning" for an account's first 14 days (:266-270). A service missing from a day that
// was read cost nothing that day.
func evaluate(account string, costs []alertingstore.Cost) []alerting.Finding {
	usage := map[string]map[string]float64{}
	read := map[string]bool{}
	unit := "USD"

	for _, c := range costs {
		read[c.Day] = true

		if ownRow.MatchString(c.Service) {
			continue
		}

		if usage[c.Day] == nil {
			usage[c.Day] = map[string]float64{}
		}

		usage[c.Day][c.Service] += c.Amount
		unit = c.Unit
	}

	latest, ok := latestDay(costs)
	if !ok {
		return nil
	}

	days := func(from, to int) ([]string, bool) {
		var out []string

		for i := from; i <= to; i++ {
			d := day(latest.AddDate(0, 0, -i))
			if !read[d] {
				return nil, false
			}

			out = append(out, d)
		}

		slices.Reverse(out)

		return out, true
	}

	services := map[string]bool{}
	for _, byService := range usage {
		for s := range byService {
			services[s] = true
		}
	}

	rise, riseRead := days(0, riseDays-1)
	base, baseRead := days(riseDays, riseDays+baselineDays-1)
	before, beforeRead := days(1, baselineDays)

	var found []alerting.Finding

	for _, s := range slices.Sorted(maps.Keys(services)) {
		if riseRead && baseRead {
			if f, ok := risen(account, s, unit, usage, base, rise); ok {
				found = append(found, f)
			}
		}

		if beforeRead {
			if f, ok := isNew(account, s, unit, usage, before, day(latest)); ok {
				found = append(found, f)
			}
		}
	}

	return found
}

// risen is the rule of decision 7 of #1757: a service's cost above its baseline, the mean of the baselineDays
// before, on each of the last riseDays days, by an amount that adds at least minMonthlyRise a month. The amount is
// the smallest of the days' rises, the rise that stayed. Its severity is critical at twice the threshold, as
// cost-guardian's _calculate_severity (analysis/anomaly_detector.py:206-224).
func risen(
	account, service, unit string, usage map[string]map[string]float64, base, rise []string,
) (alerting.Finding, bool) {
	var mean float64
	for _, d := range base {
		mean += usage[d][service]
	}

	mean /= float64(len(base))

	stayed := usage[rise[0]][service] - mean
	for _, d := range rise[1:] {
		stayed = min(stayed, usage[d][service]-mean)
	}

	monthly := stayed * daysPerMonth
	if stayed <= 0 || monthly < minMonthlyRise {
		return alerting.Finding{}, false
	}

	rows := make([][]string, 0, len(rise)+1)
	rows = append(rows, []string{fmt.Sprintf("Average of %d days to %s", len(base), base[len(base)-1]),
		money(mean, unit)})

	for _, d := range rise {
		rows = append(rows, []string{d, money(usage[d][service], unit)})
	}

	return finding(account, service, RuleRise, severity(monthly),
		fmt.Sprintf("%s costs about %s more a month", service, money(monthly, unit)),
		fmt.Sprintf("For %d days running to %s, %s in AWS account %s cost more than its %d-day average of %s a "+
			"day, by at least %s a day: about %s a month.", len(rise), rise[len(rise)-1], service, account,
			len(base), money(mean, unit), money(stayed, unit), money(monthly, unit)),
		rows), true
}

// isNew is a service that cost at least newServiceMinimum on the last day and had no row in the baselineDays
// before it, cost-guardian's _detect_new_services (analysis/anomaly_detector.py:120-155) over the services seen in
// the history (analysis/baseline.py:142-147).
func isNew(
	account, service, unit string, usage map[string]map[string]float64, before []string, last string,
) (alerting.Finding, bool) {
	cost := usage[last][service]
	if cost < newServiceMinimum {
		return alerting.Finding{}, false
	}

	for _, d := range before {
		if _, seen := usage[d][service]; seen {
			return alerting.Finding{}, false
		}
	}

	return finding(account, service, RuleNewService, severity(cost*daysPerMonth),
		fmt.Sprintf("New AWS service %s costs %s a day", service, money(cost, unit)),
		fmt.Sprintf("%s in AWS account %s cost %s on %s, and nothing in the %d days before: about %s a month at "+
			"that rate.", service, account, money(cost, unit), last, len(before), money(cost*daysPerMonth, unit)),
		[][]string{{last, money(cost, unit)}}), true
}

// readFailed is the finding of a read that failed: what failed, and the last data kept.
func readFailed(account, connection string, stored []alertingstore.Cost, err error) alerting.Finding {
	kept := "No cost of the account is stored yet."
	if latest, ok := latestDay(stored); ok {
		kept = fmt.Sprintf("The costs stored, to %s, are kept and marked stale; the next daily read fills the "+
			"missing days.", day(latest))
	}

	return alerting.Finding{
		Fingerprint: alerting.Fingerprint{Subject: account, Rule: RuleReadFailed},
		Title:       "AWS cost of account " + account + " was not read",
		Severity:    alerting.SeverityWarning,
		Labels:      map[string]string{"account": account, "connection": connection},
		Blocks: []alerting.Block{{Kind: alerting.BlockText, Text: fmt.Sprintf(
			"Cost Explorer was not read through %s: %s. %s", connection, cause(err), kept)}},
	}
}

func finding(account, service, rule string, sev alerting.Severity, title, text string, rows [][]string,
) alerting.Finding {
	return alerting.Finding{
		Fingerprint: alerting.Fingerprint{Subject: account + "/" + service, Rule: rule},
		Title:       title,
		Severity:    sev,
		Labels:      map[string]string{"account": account, "service": service},
		Blocks: []alerting.Block{
			{Kind: alerting.BlockText, Text: text},
			{Kind: alerting.BlockTable, Headers: []string{"Day", "Cost"}, Rows: rows},
		},
	}
}

// severity is a warning, critical at twice the monthly threshold (cost-guardian's _calculate_severity).
func severity(monthly float64) alerting.Severity {
	if monthly >= 2*minMonthlyRise {
		return alerting.SeverityCritical
	}

	return alerting.SeverityWarning
}

func money(amount float64, unit string) string {
	if strings.EqualFold(unit, "USD") {
		return fmt.Sprintf("$%.2f", amount)
	}

	return fmt.Sprintf("%.2f %s", amount, unit)
}
