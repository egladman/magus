package record

import "time"

const (
	MachineVersion   = "scry.machine/v1alpha1"
	ProcessVersion   = "scry.process/v1alpha1"
	ListingVersion   = "scry.listing/v1alpha1"
	RightsVersion    = "scry.rights/v1alpha1"
	AnswerVersion    = "scry.answer/v1alpha1"
	ContainerVersion = "scry.container/v1alpha1"
)

type Measure string

const (
	MeasureFootprint Measure = "footprint"
	// MeasureFootprintEstimate is a footprint summed from process status
	// when the precise source was unreadable.
	MeasureFootprintEstimate Measure = "footprint~"
	MeasureResident          Measure = "resident"
	MeasureTotal             Measure = "total"
	MeasureAvailable         Measure = "available"
	// MeasureGroupCurrent and MeasureGroupMax are the caller's cgroup v2 usage and limit.
	MeasureGroupCurrent Measure = "memory.current"
	MeasureGroupMax     Measure = "memory.max"
)

type ID struct {
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
}

type Memory struct {
	Measure Measure `json:"measure"`
	Bytes   uint64  `json:"bytes"`
	Source  string  `json:"source"`
}

type Unread struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

type Machine struct {
	Version string   `json:"api_version"`
	OS      string   `json:"os"`
	Memory  []Memory `json:"memory"`
	Unread  []Unread `json:"unread,omitempty"`
}

type Process struct {
	Version string `json:"api_version"`
	ID      ID     `json:"id"`
	PPID    int    `json:"ppid"`
	Name    string `json:"name"`
	// Args is the argv with likely credentials masked; ArgsMasked reports a change.
	Args       []string `json:"args"`
	ArgsMasked bool     `json:"args_masked"`
	Memory     []Memory `json:"memory"`
	Unread     []Unread `json:"unread,omitempty"`
}

type Listing struct {
	Version string    `json:"api_version"`
	Rows    []Process `json:"rows"`
	Unread  []Unread  `json:"unread,omitempty"`
}

// Rights reports capabilities observed for this caller. Access to another
// process can differ and is reported on that process.
type Rights struct {
	Version   string   `json:"api_version"`
	Machine   bool     `json:"machine"`
	Processes bool     `json:"processes"`
	Unread    []Unread `json:"unread,omitempty"`
}

type Container struct {
	Version string `json:"api_version"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	Socket  string `json:"socket"`
}

// Answer is the envelope every scry command writes. Data holds one of the
// records above, or a string; it is null when Error is set.
type Answer struct {
	Version  string    `json:"api_version"`
	Kind     string    `json:"kind"`
	Platform string    `json:"platform"`
	At       time.Time `json:"at"`
	Data     any       `json:"data"`
	Unread   []Unread  `json:"unread"`
	Elided   *Elided   `json:"elided,omitempty"`
	Next     []Next    `json:"next"`
	Error    *Error    `json:"error"`
}

type Next struct {
	Command string `json:"command"`
	Reason  string `json:"reason,omitempty"`
}

type Error struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	URL     string `json:"url,omitempty"`
}

// Elided reports rows left out of Data; Next is the command that shows them all.
type Elided struct {
	Shown int    `json:"shown"`
	Total int    `json:"total"`
	Next  string `json:"next"`
}
