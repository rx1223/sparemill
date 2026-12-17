package protocol

type Lease struct {
	Docker        bool   `json:"docker,omitempty"`
	Repository    string `json:"-"` // Coordinator-local attribution only.
	ID            string `json:"id"`
	RunnerID      int64  `json:"runner_id,omitempty"`
	CPUs          int    `json:"cpus"`
	MemoryMiB     int    `json:"memory_mib"`
	JITConfig     string `json:"jit_config"`
	RunnerVersion string `json:"runner_version"`
	RunnerSHA256  string `json:"runner_sha256"`
}

// Keep the default Coordinator lease and the Runner's prewarmed guest aligned.
const (
	MaxSlots         = 4
	VMOverheadMiB    = 512
	DefaultCPUs      = 2
	DefaultMemoryMiB = 3072
)

type Offer struct {
	// Claim-only scheduling hint. Sent in a header so old Coordinators with
	// strict JSON decoders still accept the same request, without a retry.
	WarmReady  bool   `json:"-"`
	MaxRunners int    `json:"max_runners,omitempty"`
	Docker     bool   `json:"docker,omitempty"`
	CPUs       int    `json:"cpus"`
	MemoryMiB  int    `json:"memory_mib"`
	Arch       string `json:"arch"`
}

type PairRequest struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type Credential struct {
	Token string `json:"token"`
}

// Sharing reports only the configured limit, the usable offer, and a coarse
// reason for a reduction. The device keeps raw host measurements local.
type Sharing struct {
	MaxCPUs      int    `json:"max_cpus"`
	MaxMemoryMiB int    `json:"max_memory_mib"`
	CPUs         int    `json:"cpus"`
	MemoryMiB    int    `json:"memory_mib"`
	Reason       string `json:"reason,omitempty"`
}

// Heartbeat describes this device's ability to start new work right now.
// States and lifecycle stages contain no GitHub credentials or workflow output.
type Heartbeat struct {
	Offer
	State         string   `json:"state"`
	CapacityKnown bool     `json:"capacity_known"`
	Sharing       *Sharing `json:"sharing,omitempty"`
}

const (
	WaitingForLoad     = "waiting_for_load"
	WaitingForPower    = "waiting_for_power"
	WaitingForDisk     = "waiting_for_disk"
	WaitingForIdle     = "waiting_for_idle"
	WaitingForSchedule = "waiting_for_schedule"
)

// AdmissionBlocked means the employee enabled sharing but a host condition prevents new work.
func AdmissionBlocked(state string) bool {
	switch state {
	case WaitingForLoad, WaitingForDisk, WaitingForPower, WaitingForIdle, WaitingForSchedule:
		return true
	}
	return false
}

type Progress struct {
	LeaseID string `json:"lease_id"`
	Stage   string `json:"stage"`
}

const (
	Accepted          = "accepted"
	VMCreated         = "vm_created"
	RunnerStarting    = "runner_starting"
	RunnerInterrupted = "runner_interrupted"
	VMDeleted         = "vm_deleted"
)
