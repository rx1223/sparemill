package coordinator

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The two populations are intentionally separate. A hosted observation can
// inform estimates but never authorizes a retry or attributes work to a Mac.
type Distribution struct {
	Samples int      `json:"samples"`
	P50     *float64 `json:"p50"`
	P95     *float64 `json:"p95"`
}

type PhaseTimings struct {
	Queue   Distribution `json:"queue"`
	Setup   Distribution `json:"setup"`
	Run     Distribution `json:"run"`
	Total   Distribution `json:"total"`
	Cleanup Distribution `json:"cleanup"`
}

type JobComparison struct {
	Workflow       string       `json:"workflow"`
	Name           string       `json:"name"`
	Local          PhaseTimings `json:"local"`
	Hosted         PhaseTimings `json:"hosted"`
	MatchedMinutes int64        `json:"matched_minutes"`
	EstimatedUSD   float64      `json:"estimated_usd"`
}

type Dashboard struct {
	Routed              *Dashboard      `json:"routed,omitempty"`
	HostedAfterFailure  int             `json:"hosted_after_failure"`
	WeightedRunChange   *float64        `json:"weighted_run_change_percent"`
	WeightedTotalChange *float64        `json:"weighted_total_change_percent"`
	TodayLocal          int             `json:"today_local"`
	TodayHosted         int             `json:"today_hosted"`
	LocalJobs           int             `json:"local_jobs"`
	HostedJobs          int             `json:"hosted_jobs"`
	LocalPercent        *float64        `json:"local_percent"`
	ComparableLocal     int             `json:"comparable_local"`
	ComparableHosted    int             `json:"comparable_hosted"`
	Local               PhaseTimings    `json:"local"`
	Hosted              PhaseTimings    `json:"hosted"`
	HostedMinutes       int64           `json:"hosted_minutes"`
	HostedMinutesUSD    *float64        `json:"hosted_minutes_usd"`
	MatchedMinutes      int64           `json:"matched_minutes"`
	EstimatedUSD        *float64        `json:"estimated_usd"`
	RouteJobs           int             `json:"route_jobs"`
	RouteMinutes        int64           `json:"route_minutes"`
	RouteUSD            *float64        `json:"route_usd"`
	NetUSD              *float64        `json:"net_usd"`
	RouteRuntime        Distribution    `json:"route_runtime"`
	Comparisons         []JobComparison `json:"comparisons"`
	HostedSyncedAt      *time.Time      `json:"hosted_synced_at"`
	Partial             bool            `json:"partial"`
	SyncFailed          bool            `json:"sync_failed"`
	Pool                PoolUsage       `json:"pool"`
	Health              []HealthIssue   `json:"health"`
}

// Observed times are reported independently. VM preparation can overlap
// queue time; a missing or backwards timestamp must not look like zero.
type phaseSeries struct{ queue, setup, run, total, cleanup []int64 }

func appendDuration(dst *[]int64, v *int64) {
	if v != nil && *v >= 0 {
		*dst = append(*dst, *v)
	}
}

func (s *phaseSeries) execution(created, started, completed time.Time) {
	appendDuration(&s.queue, intervalSeconds(created, started))
	appendDuration(&s.run, intervalSeconds(started, completed))
	if !started.Before(created) {
		appendDuration(&s.total, intervalSeconds(created, completed))
	}
}

func (s *phaseSeries) add(o phaseSeries) {
	s.queue = append(s.queue, o.queue...)
	s.run = append(s.run, o.run...)
	s.total = append(s.total, o.total...)
}

func (s phaseSeries) summary() PhaseTimings {
	return PhaseTimings{Queue: distribution(s.queue), Setup: distribution(s.setup), Run: distribution(s.run), Total: distribution(s.total), Cleanup: distribution(s.cleanup)}
}

func number(n float64) *float64 { return &n }

// Median with the midpoint convention for even sample sizes. P95 uses
// nearest rank, so even a small sample exposes its slowest observation.
func distribution(v []int64) Distribution {
	n := len(v)
	if n == 0 {
		return Distribution{}
	}
	slices.Sort(v)
	return Distribution{Samples: n, P50: number((float64(v[(n-1)/2]) + float64(v[n/2])) / 2), P95: number(float64(v[(95*n+99)/100-1]))}
}

type comparisonKey struct{ workflow, name string }
type comparisonGroup struct {
	local, hosted       phaseSeries
	minutes, costMillis []int64
}

// Count all siblings of a displayed numeric shard, even if only shards
// 1 and 2 ever ran locally. Pricing and timings always use the exact name.
var shardSuffix = regexp.MustCompile(`^(.+) \(([1-9][0-9]{0,3})/([1-9][0-9]{0,3})\)$`)

func (k comparisonKey) family() comparisonKey {
	if parts := shardSuffix.FindStringSubmatch(k.name); parts != nil {
		k.name = parts[1] + " (*/" + parts[3] + ")"
	}
	return k
}

func rateMillis(arch string) int64 {
	switch arch {
	case "x64":
		return x64MillisPerMinute
	case "arm64":
		return arm64MillisPerMinute
	}
	return 0
}

// A partial rerun can report jobs that were carried forward with new IDs,
// new attempts and the very same runner and execution interval.
type executionIdentity struct {
	run, runner int64
	name        string
	start, end  int64
}

func validExecution(start, end, from, now time.Time, conclusion string) bool {
	return conclusion != "" && conclusion != "skipped" && !start.IsZero() && end.After(start) &&
		end.After(from) && !end.After(now)
}

func buildDashboard(jobs []JobRecord, samples []HostedSample, now, synced time.Time, partial, failed bool) Dashboard {
	// Copies in later attempts often arrive first in the newest-first cache.
	// Keep the original attempt for the local-failure → hosted-success check.
	from := now.UTC().AddDate(0, 0, -30)
	seen := make(map[executionIdentity]int)
	unique := make([]HostedSample, 0, len(samples))
	for _, s := range samples {
		if rateMillis(s.Arch) == 0 || s.JobID <= 0 || s.RunID <= 0 || s.RunnerID <= 0 ||
			!validExecution(s.StartedAt, s.CompletedAt, from, now, s.Conclusion) {
			continue
		}
		id := executionIdentity{s.RunID, s.RunnerID, s.Name, s.StartedAt.UnixNano(), s.CompletedAt.UnixNano()}
		if i, ok := seen[id]; ok {
			if earlierExecution(s.Attempt, s.JobID, unique[i].Attempt, unique[i].JobID) {
				unique[i] = s
			}
			continue
		}
		seen[id] = len(unique)
		unique = append(unique, s)
	}
	d := compareJobs(jobs, unique, now, synced, partial, failed, nil)
	if d.RouteJobs == 0 {
		return d
	}
	// Also offer a contemporary baseline. Include full-cloud runs and
	// attempts where GitHub reused a previous route instead of rerunning it.
	runs := make(map[int64]bool)
	for _, s := range unique {
		if s.Route {
			runs[s.RunID] = true
		}
	}
	r := compareJobs(jobs, unique, now, synced, partial, failed, runs)
	d.Routed = &r
	return d
}

func earlierExecution(attempt, id, previousAttempt, previousID int64) bool {
	if attempt == previousAttempt {
		return id < previousID
	}
	return attempt > 0 && (previousAttempt <= 0 || attempt < previousAttempt)
}

// Preserve the local shard mix. An unweighted comparison of both global
// medians can reverse the result when only a few shards run on local hosts.
type weightedTime struct{ local, expected float64 }

func (w *weightedTime) add(local []int64, hosted Distribution) {
	if hosted.P50 == nil || *hosted.P50 <= 0 {
		return
	}
	for _, v := range local {
		w.local += float64(v)
	}
	w.expected += float64(len(local)) * *hosted.P50
}

func (w weightedTime) change() *float64 {
	if w.expected <= 0 {
		return nil
	}
	return number(100 * (w.local - w.expected) / w.expected)
}

func compareJobs(jobs []JobRecord, samples []HostedSample, now, synced time.Time, partial, failed bool, runs map[int64]bool) Dashboard {
	d := Dashboard{HostedSyncedAt: timestamp(synced), Partial: partial, SyncFailed: failed, Comparisons: []JobComparison{}, Health: []HealthIssue{}}
	from := now.UTC().AddDate(0, 0, -30)
	localNow := now.Local()
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, localNow.Location())
	groups := map[comparisonKey]*comparisonGroup{}
	workflows := map[string]bool{}
	families := map[comparisonKey]bool{}
	type attemptKey struct {
		run, attempt int64
		job          comparisonKey
	}
	failedLocal := map[attemptKey]time.Time{}
	var local, hosted phaseSeries
	for _, j := range jobs {
		if j.Status != "completed" || j.StartedAt == nil || j.CompletedAt == nil ||
			!validExecution(*j.StartedAt, *j.CompletedAt, from, now, j.Conclusion) {
			continue
		}
		// Establish scope across the whole window before filtering runs.
		// An eligible workflow may have used only Hosted since adding route.
		key := comparisonKey{j.Workflow, j.Name}
		if j.Workflow != "" && j.Name != "" {
			workflows[j.Workflow] = true
			families[key.family()] = true
		}
		if runs != nil && !runs[j.RunID] {
			continue
		}
		d.LocalJobs++
		if !j.CompletedAt.Before(today) {
			d.TodayLocal++
		}
		appendDuration(&local.setup, j.PrepSeconds)
		appendDuration(&local.cleanup, j.CleanupSeconds)
		if j.Workflow == "" || j.Name == "" {
			continue
		}
		if j.Conclusion != "success" {
			if j.Conclusion == "failure" && j.Attempt > 0 {
				failedLocal[attemptKey{j.RunID, j.Attempt, key}] = *j.CompletedAt
			}
			continue
		}
		g := groups[key]
		if g == nil {
			g = &comparisonGroup{}
			groups[key] = g
		}
		var created time.Time
		if j.CreatedAt != nil {
			created = *j.CreatedAt
		}
		g.local.execution(created, *j.StartedAt, *j.CompletedAt)
		appendDuration(&g.local.setup, j.PrepSeconds)
		appendDuration(&g.local.cleanup, j.CleanupSeconds)
	}
	var hostedMillis, routeMillis int64
	var routeTimes []int64
	seenIDs := make(map[int64]bool)
	for _, s := range samples {
		if !workflows[s.Workflow] || (runs != nil && !runs[s.RunID]) || seenIDs[s.JobID] {
			continue
		}
		seenIDs[s.JobID] = true
		rate := rateMillis(s.Arch)
		minutes := 1 + int64((s.CompletedAt.Sub(s.StartedAt)-1)/time.Minute)
		if s.Route {
			routeMillis += minutes * rate
			d.RouteMinutes += minutes
			d.RouteJobs++
			appendDuration(&routeTimes, intervalSeconds(s.StartedAt, s.CompletedAt))
			continue
		}
		key := comparisonKey{s.Workflow, s.Name}
		if !families[key.family()] {
			continue
		}
		d.HostedJobs++
		if !s.CompletedAt.Before(today) {
			d.TodayHosted++
		}
		hostedMillis += minutes * rate
		d.HostedMinutes += minutes
		previous := attemptKey{s.RunID, s.Attempt - 1, key}
		if ended, ok := failedLocal[previous]; ok && s.Conclusion == "success" && !s.StartedAt.Before(ended) {
			d.HostedAfterFailure++
			delete(failedLocal, previous)
		}
		if g := groups[key]; g != nil && s.Conclusion == "success" {
			g.hosted.execution(s.CreatedAt, s.StartedAt, s.CompletedAt)
			g.minutes = append(g.minutes, minutes)
			g.costMillis = append(g.costMillis, minutes*rate)
		}
	}
	d.RouteRuntime = distribution(routeTimes)
	if !synced.IsZero() || d.HostedJobs+d.RouteJobs > 0 {
		if d.LocalJobs+d.HostedJobs > 0 {
			d.LocalPercent = number(float64(d.LocalJobs) * 100 / float64(d.LocalJobs+d.HostedJobs))
		}
		d.RouteUSD = number(float64(routeMillis) / 1000)
		d.HostedMinutesUSD = number(float64(hostedMillis) / 1000)
	}
	// Match each successful local job to its own group's hosted median.
	// Median billable minutes can end in .5; round only the displayed totals.
	var avoidedMinutes, avoidedMillis float64
	var run, total weightedTime
	for k, g := range groups {
		if len(g.hosted.run) == 0 {
			continue
		}
		n := float64(len(g.local.run))
		minutes := *distribution(g.minutes).P50 * n
		millis := *distribution(g.costMillis).P50 * n
		avoidedMinutes += minutes
		avoidedMillis += millis
		local.add(g.local)
		hosted.add(g.hosted)
		h := g.hosted.summary()
		run.add(g.local.run, h.Run)
		total.add(g.local.total, h.Total)
		d.Comparisons = append(d.Comparisons, JobComparison{
			Workflow: k.workflow, Name: k.name, Local: g.local.summary(), Hosted: h,
			MatchedMinutes: int64(math.Round(minutes)), EstimatedUSD: millis / 1000,
		})
	}
	slices.SortFunc(d.Comparisons, func(a, b JobComparison) int {
		if a.Workflow != b.Workflow {
			return strings.Compare(a.Workflow, b.Workflow)
		}
		return strings.Compare(a.Name, b.Name)
	})
	d.Local = local.summary()
	d.WeightedRunChange = run.change()
	d.WeightedTotalChange = total.change()
	d.Hosted = hosted.summary()
	d.ComparableLocal, d.ComparableHosted = len(local.run), len(hosted.run)
	if d.ComparableLocal > 0 {
		d.MatchedMinutes = int64(math.Round(avoidedMinutes))
		d.EstimatedUSD = number(avoidedMillis / 1000)
		d.NetUSD = number((avoidedMillis - float64(routeMillis)) / 1000)
	}
	if failed {
		d.Health = append(d.Health, HealthIssue{"hosted_sync", 1})
	}
	if d.HostedAfterFailure > 0 {
		d.Health = append(d.Health, HealthIssue{"hosted_after_failure", d.HostedAfterFailure})
	}
	return d
}
