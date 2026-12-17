// Package coordinator translates GitHub queue demand into one-job VM leases.
package coordinator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/githubapp"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// AppInstallation contains only a local key reference. The private key and
// short-lived installation tokens never enter the settings journal.
type AppInstallation struct {
	AppID, InstallationID int64
	Slug, KeyRef          string
	TokenPolicy           githubapp.TokenPolicy `json:",omitempty"`
}

type Settings struct {
	Repository, GitHubToken string
	AuthMode                string           `json:",omitempty"`
	GitHubApp               *AppInstallation `json:",omitempty"`
	DefaultArch             string
	CPUs, MemoryMiB         int
	AutoRetryRunnerLoss     bool
	TrustedBranches         bool
	Docker                  bool
	HostedFallback          bool
	SmartFallback           bool `json:",omitempty"`
	SmartScheduling         bool `json:",omitempty"`
	SchedulingMinCPUs       int  `json:",omitempty"`
}

const (
	leaseTTL          = 3 * time.Minute
	leasePrivacyGrace = 10 * time.Minute // measured from GitHub's last successful repository check
	idleStartupGrace  = 15 * time.Minute
	scanInterval      = 45 * time.Second
	runnerVersion     = protocol.RunnerVersion
)

var runnerHashes = map[string]string{"arm64": protocol.RunnerSHA256("arm64"), "x64": protocol.RunnerSHA256("x64")}

var ErrLeaseInvalid = errors.New("lease is no longer active for this device")
var repoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$`)

type reservation struct {
	Device, Arch   string
	AutoArch       bool   `json:",omitempty"`
	Pool           string `json:",omitempty"` // empty in earlier journals means the unsized architecture pool
	RunnerID       int64
	Expires        time.Time
	VerifiedAt     time.Time `json:",omitempty"`
	CheckIdleAfter time.Time
	Smart          *smartLease `json:",omitempty"`
	issuedAt       time.Time   // compare in-process grants with in-memory peer observations
	Finished       bool
}
type ledger struct {
	Repository   string
	Reservations map[string]reservation
	SmartGrants  map[string]smartGrant `json:",omitempty"`
}
type Coordinator struct {
	isolatedHistory   bool
	settings          Settings
	history           jobHistory
	comparisons       hostedJournal
	hosted            hostedWriter
	smartSource       *githubapp.Source // protected by api.mu
	smartAPI          *githubAPI
	smartBranch       *githubAPI
	api               githubAPI
	file              string
	mu                sync.Mutex
	state             ledger
	smartSignalFailed bool // guarded by mu, independent of queue scan cache
	clock             func() time.Time

	claimMu     sync.Mutex // One scan or registration at a time across all polling devices.
	queue       QueueSnapshot
	busy        map[int64]bool
	permits     map[string]*poolDemand
	preferSince time.Time // guarded by claimMu, cleared after a successful placement
	nextScan    time.Time
	warmScan    warmScanState // shared by all devices, under claimMu
	pendingScan *queueBatch
	scanCursor  *queueCursor
	scanErr     error
	excluded    []workflowRun // protected by claimMu
	policyMu    sync.Mutex    // isolated from scheduling / renewals
	policy      policyView

	privacyMu  sync.Mutex
	checkedAt  time.Time
	branch     string
	privacyErr error
}

func New(settings Settings, stateDir string) (*Coordinator, error) {
	return NewWithKeyDir(settings, stateDir, stateDir)
}

// NewWithKeyDir isolates this repository's journals in stateDir while looking
// up its GitHub App key in the Coordinator's shared, owner-only key store.
// Each repository still has its own installation token and refresh cache.
func NewWithKeyDir(settings Settings, stateDir, keyDir string) (*Coordinator, error) {
	name := strings.Split(settings.Repository, "/")
	app := settings.AuthMode == "app"
	if !repoPattern.MatchString(settings.Repository) || name[1] == "." || name[1] == ".." || settings.CPUs < 1 || settings.MemoryMiB < 1 {
		return nil, errors.New("a valid owner/repository and positive VM resources are required")
	}
	if settings.SchedulingMinCPUs < 0 || settings.SchedulingMinCPUs > settings.CPUs {
		return nil, errors.New("智能调度的最低 vCPU 必须介于 0 和仓库默认 vCPU 之间")
	}
	if app && settings.GitHubApp == nil || !app && (settings.AuthMode != "" && settings.AuthMode != "pat" || strings.TrimSpace(settings.GitHubToken) == "") {
		return nil, errors.New("missing or invalid GitHub credentials")
	}
	if settings.DefaultArch != "" && !ValidArchPolicy(settings.DefaultArch) {
		return nil, errors.New("仓库默认架构须为 auto、arm64 或 x64")
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	c := &Coordinator{isolatedHistory: stateDir != keyDir, settings: settings, file: filepath.Join(stateDir, "coordinator-leases.json"), clock: time.Now,
		state: ledger{Repository: settings.Repository, Reservations: map[string]reservation{}},
	}
	c.history.autoRetry = settings.AutoRetryRunnerLoss
	c.history.open(stateDir, settings.Repository)
	c.comparisons.open(stateDir, settings.Repository)
	for _, e := range c.history.entries {
		if e.Retry.Generic && e.Retry.holds() && archPolicy(e.Evidence.Arch, e.Retry.AutoArch) != settings.DefaultArch {
			return nil, errors.New("使用仓库默认架构的任务正在重跑，请在重跑结束后更改默认架构")
		}
	}
	c.api = newGitHubAPI(settings.Repository, settings.GitHubToken)
	if app {
		c.api.useApp(keyDir, settings.Repository, *settings.GitHubApp)
	}
	data, err := os.ReadFile(c.file)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	var state ledger
	if err := json.Unmarshal(data, &state); err != nil || state.Reservations == nil {
		return nil, errors.New("invalid coordinator lease journal")
	}
	if !strings.EqualFold(state.Repository, settings.Repository) && len(state.Reservations) > 0 {
		return nil, errors.New("previous repository still has leases to clean up")
	}
	for id, r := range state.Reservations {
		if p, ok := parsePoolLabel(r.Pool); ok && p.Arch == "" && archPolicy(r.Arch, r.AutoArch) != settings.DefaultArch {
			return nil, errors.New("请等待现有 sparemill Runner 注销后再更改仓库默认架构")
		}
		if r.VerifiedAt.IsZero() {
			// Earlier journals only extended a lease after checking privacy,
			// possibly from the scan cache. Use its oldest possible check.
			r.VerifiedAt = r.Expires.Add(-leaseTTL - scanInterval)
			state.Reservations[id] = r
		}
	}
	c.state.Reservations = state.Reservations
	if strings.EqualFold(state.Repository, settings.Repository) {
		c.state.SmartGrants = state.SmartGrants
	}
	return c, nil
}

// SetDefaultArch publishes the first repository choice after it is saved.
// Editing an existing choice goes through New and its registration checks.
func (c *Coordinator) SetDefaultArch(arch string) {
	c.claimMu.Lock()
	defer c.claimMu.Unlock()
	if c.settings.DefaultArch == "" && ValidArchPolicy(arch) {
		c.settings.DefaultArch = arch
		c.resetScan()
	}
}

// Check verifies the configured private repository and read access to its
// workflow queue and runner registrations, without minting a credential.
func (c *Coordinator) Check(ctx context.Context) error {
	if _, err := c.privateBranch(ctx, true); err != nil {
		if errors.Is(err, errNotPrivate) {
			return errors.New("需要目标私有仓库的地址。请在 GitHub 核对仓库名称和可见性")
		}
		return c.api.setupCheckError(err, "仓库", "检查 Resource owner，并在 Only select repositories 中选中目标私库")
	}
	return c.api.checkActionsAccess(ctx)
}

// update commits the new state before making it visible to other goroutines. Caller holds mu.
func (c *Coordinator) update(change func(map[string]reservation)) error {
	return c.updateLedger(func(next *ledger) { change(next.Reservations) })
}

func (c *Coordinator) updateLedger(change func(*ledger)) error {
	next := ledger{Repository: c.settings.Repository, Reservations: make(map[string]reservation, len(c.state.Reservations))}
	if len(c.state.SmartGrants) > 0 {
		next.SmartGrants = make(map[string]smartGrant)
		now := c.clock()
		for id, grant := range c.state.SmartGrants {
			if now.Before(grant.Deadline) {
				next.SmartGrants[id] = grant
			}
		}
	}
	for id, r := range c.state.Reservations {
		next.Reservations[id] = r
	}
	change(&next)
	if err := store.Save(c.file, next); err != nil {
		return err
	}
	c.state = next
	return nil
}

func (c *Coordinator) privateBranch(ctx context.Context, force bool) (string, error) {
	branch, _, err := c.checkRepository(ctx, force)
	return branch, err
}

func (c *Coordinator) checkRepository(ctx context.Context, force bool) (string, time.Time, error) {
	c.privacyMu.Lock()
	defer c.privacyMu.Unlock()
	if !force && c.clock().Before(c.checkedAt.Add(scanInterval)) {
		return c.branch, c.checkedAt, c.privacyErr
	}
	branch, err := c.repository(ctx)
	// A caller losing its HTTP connection should not poison the shared cache.
	if ctx.Err() != nil {
		return "", time.Time{}, ctx.Err()
	}
	c.branch, c.privacyErr = branch, err
	c.checkedAt = c.clock()
	if repositoryAccessRevoked(err) {
		c.mu.Lock()
		if len(c.state.Reservations) > 0 {
			if saveErr := c.update(func(rs map[string]reservation) {
				for id, r := range rs {
					r.Finished = true
					rs[id] = r
				}
			}); saveErr != nil {
				err = saveErr
			}
		}
		c.mu.Unlock()
	}
	return branch, c.checkedAt, err
}

func repositoryAccessRevoked(err error) bool {
	return errors.Is(err, githubapp.ErrAccessDenied) || errors.Is(err, errNotPrivate) || (!errors.Is(err, errRateLimited) &&
		(errors.Is(err, apiStatus(401)) || errors.Is(err, apiStatus(403)) || errors.Is(err, apiStatus(404))))
}

func temporaryRepositoryError(err error) bool {
	var status apiStatus
	return errors.Is(err, githubapp.ErrUnavailable) || errors.Is(err, errRateLimited) || (errors.As(err, &status) && (status == 408 || status >= 500 && status < 600))
}

func (c *Coordinator) Claim(ctx context.Context, deviceID string, cpus, memoryMiB int, arch string) (*protocol.Lease, error) {
	return c.ClaimOffer(ctx, deviceID, protocol.Offer{CPUs: cpus, MemoryMiB: memoryMiB, Arch: arch})
}
func (c *Coordinator) ClaimOffer(ctx context.Context, deviceID string, offer protocol.Offer) (*protocol.Lease, error) {
	return c.ClaimWithFleet(ctx, deviceID, offer, nil)
}

// ClaimWithFleet uses the eligible peers' last observations for placement.
// Only the polling device can actually receive a lease, against its live offer.
func (c *Coordinator) ClaimWithFleet(ctx context.Context, deviceID string, offer protocol.Offer, observe func() Fleet) (*protocol.Lease, error) {
	cpus, memoryMiB, arch := offer.CPUs, offer.MemoryMiB, offer.Arch
	if offer.MaxRunners < 0 || offer.MaxRunners > protocol.MaxSlots || c.settings.Docker && !offer.Docker {
		return nil, nil
	}
	if deviceID == "" || len(deviceID) > 256 {
		return nil, errors.New("invalid device identity")
	}
	if runnerHashes[arch] == "" || cpus < 1 || memoryMiB < 1 {
		return nil, nil
	}
	if !c.lockForOffer(ctx) {
		return nil, ctx.Err()
	}
	defer c.claimMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	occupied := c.reservationsLocked(deviceID, nil)
	c.mu.Unlock()
	if occupied >= max(offer.MaxRunners, 1) {
		return nil, nil
	}
	if err := c.refreshQueue(ctx); err != nil {
		return nil, err
	}
	if offer.WarmReady && c.warmRunChanged(ctx, offer) {
		// A hint can only invalidate an empty cache. Scan and authorize
		// through the same path as a cold claim, including the live recheck.
		c.nextScan = time.Time{}
		if err := c.refreshQueue(ctx); err != nil {
			return nil, err
		}
	}
	// GitHub assigns a queued job to any matching registration. Until an
	// outstanding rerun is accounted for, keep its original device out of
	// the pool even if it has already reconnected.
	if c.retryBlocksDevice(deviceID, arch) {
		return nil, nil
	}
	var pool *poolDemand
	if c.settings.SmartScheduling {
		// A queue scan or earlier JIT registration may have taken seconds.
		// Read peers only now, and never subtract guest resources twice.
		var fleet Fleet
		if observe != nil {
			fleet = observe()
		}
		pool, cpus, memoryMiB = c.schedule(deviceID, offer, occupied+fleet.OccupiedElsewhere, fleet.Peers)
		if fleet.CompetingDemand && pool != nil && pool.elastic() && cpus > c.settings.CPUs {
			cpus, memoryMiB = c.settings.CPUs, c.settings.MemoryMiB
		}
	} else if pool = c.fittingPool(arch, cpus, memoryMiB); pool != nil {
		cpus, memoryMiB = pool.cpus, pool.memoryMiB
	}
	if pool == nil {
		return nil, nil
	}
	// Boosting an elastic job beyond the ready guest's size makes Runner
	// discard that guest and cold-start a new one, missing a short route.
	// Never enlarge the live offer or reduce a required minimum.
	if offer.WarmReady && pool.smart != nil && pool.smart.short() && !c.settings.Docker &&
		pool.cpus <= protocol.DefaultCPUs && pool.memoryMiB == protocol.DefaultMemoryMiB &&
		cpus >= protocol.DefaultCPUs && memoryMiB >= protocol.DefaultMemoryMiB {
		cpus, memoryMiB = protocol.DefaultCPUs, protocol.DefaultMemoryMiB
	}
	// Recheck visibility immediately before minting every credential.
	branch, verifiedAt, err := c.checkRepository(ctx, true)
	if err != nil {
		c.permits = nil
		return nil, err
	}
	if branch != c.queue.DefaultBranch {
		c.resetScan()
		return nil, nil
	}
	// Queue observations can be reused for 45 seconds. Do not reuse a
	// cached permission or branch tip to authorize a fresh credential.
	if pool.smart != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, pool.smart.Deadline.Sub(c.clock()))
		defer cancel()
		if !c.recheckRoute(ctx, pool.smart, branch) {
			pool.count = 0
			return nil, nil
		}
	} else if len(pool.trusted) > 0 {
		reason, err := c.verifyTrust(ctx, *pool.trusted[0], &trustChecks{})
		if err != nil || reason != "" {
			c.resetScan()
			return nil, err
		}
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(raw[:])
	// Share the same permit across both architectures. Resolve it only here,
	// while claimMu serializes offers, and always persist the real host ISA.
	r := reservation{
		Device: deviceID, Arch: arch, AutoArch: pool.arch == AutoArch, Pool: pool.key,
		Expires: c.clock().Add(leaseTTL), VerifiedAt: verifiedAt, CheckIdleAfter: c.clock().Add(idleStartupGrace),
	}
	c.mu.Lock()
	label := pool.key
	if pool.smart != nil {
		if !c.canReserveSmart(pool.smart) {
			c.mu.Unlock()
			pool.count = 0
			return nil, nil
		}
		var suffix [8]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			c.mu.Unlock()
			return nil, err
		}
		label = pool.smart.label(hex.EncodeToString(suffix[:]))
		r.Smart = &smartLease{JobID: pool.smart.job.ID, Label: label, SHA: pool.smart.run.HeadSHA, Deadline: pool.smart.Deadline,
			Short: pool.smart.short()}
		r.CheckIdleAfter = pool.smart.Deadline.Add(smartIdleGrace)
	}
	err = c.updateLedger(func(next *ledger) {
		next.Reservations[id] = r
		if r.Smart != nil {
			if next.SmartGrants == nil {
				next.SmartGrants = map[string]smartGrant{}
			}
			g := next.SmartGrants[r.Pool]
			g.Deadline = r.Smart.Deadline
			g.Count++
			next.SmartGrants[r.Pool] = g
		}
	})
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	c.preferSince = time.Time{}
	pool.count--
	if len(pool.trusted) > 0 {
		pool.trusted = pool.trusted[1:]
	}
	// Keep the reservation even if a POST response is lost. Reconciliation finds it by name.
	if r.Smart != nil && !c.clock().Before(r.Smart.Deadline) {
		return nil, c.Finish(ctx, deviceID, id)
	}
	runnerID, config, err := c.register(ctx, id, label)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r = c.state.Reservations[id]
	r.issuedAt = c.clock()
	r.RunnerID = runnerID
	if r.Smart != nil && !c.clock().Before(r.Smart.Deadline) {
		r.Finished = true
	}
	if err := c.update(func(rs map[string]reservation) { rs[id] = r }); err != nil {
		return nil, err
	}
	if r.Finished || !c.clock().Before(r.Expires) {
		return nil, ErrLeaseInvalid
	}
	return &protocol.Lease{Docker: c.settings.Docker, Repository: c.settings.Repository, ID: id, RunnerID: runnerID, CPUs: cpus, MemoryMiB: memoryMiB, JITConfig: config, RunnerVersion: runnerVersion, RunnerSHA256: runnerHashes[arch]}, nil
}

// When GitHub timestamps match, prefer the job that needs this architecture.
// A device of the other architecture can still take the flexible job.
func (p *poolDemand) precedes(other *poolDemand) bool {
	if !p.oldest.Equal(other.oldest) {
		return p.oldest.Before(other.oldest)
	}
	if (p.arch == AutoArch) != (other.arch == AutoArch) {
		return other.arch == AutoArch
	}
	return p.key < other.key
}

// Each JIT can serve exactly one pool. Select the oldest compatible demand.
func (c *Coordinator) fittingPool(arch string, cpus, memoryMiB int) *poolDemand {
	var best *poolDemand
	for _, pool := range c.permits {
		if pool.count <= 0 || (pool.smart != nil && !c.clock().Before(pool.smart.Deadline)) || !MatchesArch(pool.arch, arch) || pool.cpus > cpus || pool.memoryMiB > memoryMiB {
			continue
		}
		if best == nil || pool.precedes(best) {
			best = pool
		}
	}
	return best
}

func (c *Coordinator) Renew(ctx context.Context, deviceID, leaseID string) error {
	c.mu.Lock()
	r, ok := c.state.Reservations[leaseID]
	c.mu.Unlock()
	if !ok || r.Device != deviceID || r.Finished || !c.clock().Before(r.Expires) {
		return ErrLeaseInvalid
	}
	_, checkedAt, err := c.checkRepository(ctx, false)
	if repositoryAccessRevoked(err) {
		return ErrLeaseInvalid
	}
	if err != nil && !temporaryRepositoryError(err) {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok = c.state.Reservations[leaseID]
	now := c.clock()
	if !ok || r.Device != deviceID || r.Finished || !now.Before(r.Expires) {
		return ErrLeaseInvalid
	}
	r.Expires = now.Add(leaseTTL)
	if err == nil {
		r.VerifiedAt = checkedAt
	} else {
		// Only already-authorized leases get grace. Keep the successful
		// observation in the journal so renewals and restarts cannot extend it.
		limit := r.VerifiedAt.Add(leasePrivacyGrace)
		if !now.Before(limit) {
			return ErrLeaseInvalid
		}
		if limit.Before(r.Expires) {
			r.Expires = limit
		}
	}
	return c.update(func(rs map[string]reservation) { rs[leaseID] = r })
}

func (c *Coordinator) Finish(_ context.Context, deviceID, leaseID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.state.Reservations[leaseID]
	if !ok {
		return nil
	}
	if r.Device != deviceID {
		return ErrLeaseInvalid
	}
	if r.Finished {
		return nil
	}
	r.Finished = true
	return c.update(func(rs map[string]reservation) { rs[leaseID] = r })
}

func (c *Coordinator) Active() int {
	return c.countActive(nil)
}

// AddActiveByDevice adds this repository's active leases to a desktop snapshot.
// One device may run several jobs across repositories, including paused ones.
func (c *Coordinator) AddActiveByDevice(counts map[string]int) {
	c.countActive(counts)
}

func (c *Coordinator) countActive(counts map[string]int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	now := c.clock()
	for _, r := range c.state.Reservations {
		if !r.Finished && now.Before(r.Expires) {
			n++
			if counts != nil {
				counts[r.Device]++
			}
		}
	}
	return n
}

func (c *Coordinator) reap(ctx context.Context) error {
	// A visibility change can retire a reservation while its JIT POST is in
	// flight. Wait for the numeric runner ID before reconciling that record.
	c.claimMu.Lock()
	defer c.claimMu.Unlock()
	c.mu.Lock()
	expired := map[string]reservation{}
	for id, r := range c.state.Reservations {
		if r.Finished || !c.clock().Before(r.Expires) {
			expired[id] = r
		}
	}
	c.mu.Unlock()
	var failures []error
	for id, r := range expired {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if c.settings.AutoRetryRunnerLoss && !r.Finished {
			if err := c.observeLeaseLoss(ctx, id, r); err != nil {
				failures = append(failures, err)
				// Removing the registration can itself finish the GitHub job.
				// Allow observation to recover first, but still retire abandoned
				// registrations if the job API stays unavailable.
				if c.clock().Before(r.Expires.Add(leaseTTL)) {
					continue
				}
			}
		}
		if err := c.unregister(ctx, id, r.RunnerID); err != nil {
			failures = append(failures, err)
			continue
		}
		c.mu.Lock()
		err := c.update(func(rs map[string]reservation) { delete(rs, id) })
		c.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return errors.Join(failures...)
}

// Jobs may be cancelled or assigned elsewhere while a VM boots. Release an unused
// registration after the startup window without imposing that timeout on a busy VM.
func (c *Coordinator) expireIdle(ctx context.Context) error {
	c.mu.Lock()
	candidates := map[string]int64{}
	for id, r := range c.state.Reservations {
		if r.RunnerID != 0 && !r.Finished && c.clock().Before(r.Expires) && !r.CheckIdleAfter.IsZero() && !c.clock().Before(r.CheckIdleAfter) {
			candidates[id] = r.RunnerID
		}
	}
	c.mu.Unlock()
	for id, runnerID := range candidates {
		busy, err := c.runnerBusy(ctx, runnerID)
		if err != nil {
			return err
		}
		c.mu.Lock()
		r, ok := c.state.Reservations[id]
		if ok && !r.Finished {
			r.CheckIdleAfter = time.Time{}
			r.Finished = !busy
			err = c.update(func(rs map[string]reservation) { rs[id] = r })
		}
		c.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// Maintain removes abandoned GitHub registrations even when no device is polling.
func (c *Coordinator) Maintain(ctx context.Context, reg *deviceapi.Registry) {
	if c.settings.SmartFallback {
		done := make(chan struct{})
		go func() { defer close(done); c.maintainSmart(ctx, reg) }()
		defer func() { <-done }()
	}
	defer func() {
		c.claimMu.Lock()
		defer c.claimMu.Unlock()
		c.resetScan()
	}()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if c.Active() > 0 {
			if _, err := c.privateBranch(ctx, false); err != nil && ctx.Err() == nil {
				log.Printf("coordinator repository check: %v", err)
			}
		}
		if err := c.expireIdle(ctx); err != nil && ctx.Err() == nil {
			log.Printf("coordinator idle runner check: %v", err)
		}
		if err := c.reap(ctx); err != nil && ctx.Err() == nil {
			log.Printf("coordinator cleanup: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
