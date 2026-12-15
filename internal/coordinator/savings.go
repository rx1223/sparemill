package coordinator

import "time"

// Standard two-core GitHub-hosted Linux rates, in thousandths of a US dollar.
// https://docs.github.com/en/billing/reference/actions-runner-pricing
const (
	x64MillisPerMinute   = 6
	arm64MillisPerMinute = 5
)

// SavingsReport estimates the list price of the same job runtimes on standard
// Linux runners. It cannot infer actual cloud runtimes, free allowances,
// discounts or local operating costs. Only retained records are available.
type SavingsReport struct {
	WindowDays        int       `json:"window_days"`
	WindowStart       time.Time `json:"window_start"`
	WindowEnd         time.Time `json:"window_end"`
	HistoryLimit      int       `json:"history_limit"`
	HistoryAtLimit    bool      `json:"history_at_limit"`
	Jobs              int       `json:"jobs"`
	Excluded          int       `json:"excluded"`
	Minutes           int64     `json:"minutes"`
	X64Minutes        int64     `json:"x64_minutes"`
	ARM64Minutes      int64     `json:"arm64_minutes"`
	X64USDPerMinute   float64   `json:"x64_usd_per_minute"`
	ARM64USDPerMinute float64   `json:"arm64_usd_per_minute"`
	EstimatedUSD      float64   `json:"estimated_usd"`
}

// JobReport supplies one row per GitHub job ID after verifying the runner ID
// and lease name against the device journal. Separate attempts, including
// failed jobs, consume minutes independently. Queue and VM setup time do not.
func estimateSavings(jobs []JobRecord, now time.Time) SavingsReport {
	const days = 30
	s := SavingsReport{
		WindowDays: days, WindowStart: now.UTC().AddDate(0, 0, -days), WindowEnd: now.UTC(),
		HistoryLimit: maxTrackedJobs, HistoryAtLimit: len(jobs) >= maxTrackedJobs,
		X64USDPerMinute: x64MillisPerMinute / 1000.0, ARM64USDPerMinute: arm64MillisPerMinute / 1000.0,
	}
	for _, j := range jobs {
		if j.Status != "completed" {
			continue
		}
		if j.CompletedAt != nil && !j.CompletedAt.After(s.WindowStart) {
			continue
		}
		if j.CompletedAt == nil || j.CompletedAt.After(s.WindowEnd) || j.StartedAt == nil ||
			!j.CompletedAt.After(*j.StartedAt) || j.Conclusion == "" || j.Conclusion == "skipped" {
			s.Excluded++
			continue
		}
		// Round each positive duration up once, before adding it to the total.
		minutes := 1 + int64((j.CompletedAt.Sub(*j.StartedAt)-1)/time.Minute)
		switch j.Arch {
		case "x64":
			s.X64Minutes += minutes
		case "arm64":
			s.ARM64Minutes += minutes
		default:
			s.Excluded++
			continue
		}
		s.Jobs++
	}
	s.Minutes = s.X64Minutes + s.ARM64Minutes
	s.EstimatedUSD = float64(s.X64Minutes*x64MillisPerMinute+s.ARM64Minutes*arm64MillisPerMinute) / 1000
	return s
}
