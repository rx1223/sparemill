package coordinator

import (
	"slices"
	"time"
)

type JobTiming struct {
	Workflow      string `json:"workflow"`
	Name          string `json:"name"`
	Arch          string `json:"arch"`
	Samples       int    `json:"samples"`
	MedianSeconds int64  `json:"median_seconds"`
}

// The three stages can overlap. In particular creation-to-start includes
// waiting on dependencies and can include VM setup. Never add their medians.
type JobInsights struct {
	MinimumSamples int        `json:"minimum_samples"`
	LongestWait    *JobTiming `json:"longest_wait"`
	LongestSetup   *JobTiming `json:"longest_setup"`
	LongestRun     *JobTiming `json:"longest_run"`
	PassedOnRetry  int        `json:"passed_on_retry"`
}

type jobSeries struct{ workflow, name, arch string }

func seriesFor(j *JobRecord) jobSeries {
	return jobSeries{j.Workflow, j.Name, j.Arch}
}

type timingSamples struct {
	wait, setup, run []int64
	typicalRun       int64
}

const minimumSamples = 3

func (k jobSeries) timing(seconds []int64) *JobTiming {
	if len(seconds) < minimumSamples {
		return nil
	}
	slices.Sort(seconds)
	mid := len(seconds) / 2
	median := (seconds[mid] + seconds[(len(seconds)-1)/2]) / 2
	return &JobTiming{Workflow: k.workflow, Name: k.name, Arch: k.arch, Samples: len(seconds), MedianSeconds: median}
}

func longerTiming(a, b *JobTiming) *JobTiming {
	if a == nil {
		return b
	}
	if b == nil || a.MedianSeconds > b.MedianSeconds {
		return a
	}
	// Break ties consistently, independently of Go's map iteration order.
	if a.MedianSeconds == b.MedianSeconds &&
		slices.Compare([]string{a.Workflow, a.Name, a.Arch}, []string{b.Workflow, b.Name, b.Arch}) < 0 {
		return a
	}
	return b
}

// analyzeJobs uses only the repository's verified history. It fills estimates
// on the snapshot, never the journal. A nil estimate means unknown, zero means
// the job has already reached its historical median and may still be running.
func analyzeJobs(jobs []JobRecord, start, now time.Time) JobInsights {
	result := JobInsights{MinimumSamples: minimumSamples}
	groups := make(map[jobSeries]*timingSamples)
	type attempt struct {
		jobSeries
		runID, number int64
	}
	attempts := make(map[attempt]*JobRecord)
	for i := range jobs {
		j := &jobs[i]
		if j.Status != "completed" || j.CompletedAt == nil || !j.CompletedAt.After(start) || j.CompletedAt.After(now) ||
			j.Workflow == "" || j.Name == "" || (j.Arch != "x64" && j.Arch != "arm64") {
			continue
		}
		key := seriesFor(j)
		if j.Attempt > 0 && j.RunID > 0 {
			a := attempt{key, j.RunID, j.Attempt}
			if _, exists := attempts[a]; exists {
				// A matrix can give multiple jobs the same display name.
				attempts[a] = nil
			} else {
				attempts[a] = j
			}
		}
		if j.Conclusion != "success" || j.RunSeconds == nil || *j.RunSeconds <= 0 {
			continue
		}
		g := groups[key]
		if g == nil {
			g = &timingSamples{}
			groups[key] = g
		}
		g.run = append(g.run, *j.RunSeconds)
		if j.QueueSeconds != nil {
			g.wait = append(g.wait, *j.QueueSeconds)
		}
		if j.PrepSeconds != nil {
			g.setup = append(g.setup, *j.PrepSeconds)
		}
	}
	for key, g := range groups {
		result.LongestWait = longerTiming(result.LongestWait, key.timing(g.wait))
		result.LongestSetup = longerTiming(result.LongestSetup, key.timing(g.setup))
		if run := key.timing(g.run); run != nil {
			result.LongestRun = longerTiming(result.LongestRun, run)
			g.typicalRun = run.MedianSeconds
		}
	}
	// A rerun passing is an observation, not evidence of a particular cause.
	for a, job := range attempts {
		if job == nil || a.number < 2 || job.Conclusion != "success" || job.StartedAt == nil || job.StartedAt.After(*job.CompletedAt) {
			continue
		}
		a.number--
		if prev := attempts[a]; prev != nil && prev.Conclusion == "failure" && !prev.CompletedAt.After(*job.StartedAt) {
			result.PassedOnRetry++
		}
	}
	for i := range jobs {
		j := &jobs[i]
		if j.Status != "in_progress" || j.DeletedAt != nil {
			continue
		}
		g := groups[seriesFor(j)]
		if g == nil {
			continue
		}
		j.EstimateSamples = len(g.run)
		if g.typicalRun == 0 || j.StartedAt == nil || j.StartedAt.After(now) {
			continue
		}
		left := max(0, g.typicalRun-int64(now.Sub(*j.StartedAt)/time.Second))
		j.EstimatedRemainingSeconds = &left
	}
	return result
}
