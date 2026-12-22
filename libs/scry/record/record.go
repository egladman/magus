package record

import "time"

const (
	MachineGroup = "scry.machine/v1alpha1"
	ProcessGroup = "scry.process/v1alpha1"
	ListingGroup = "scry.listing/v1alpha1"
	RightsGroup  = "scry.rights/v1alpha1"
)

type ID struct {
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
}

type Memory struct {
	Measure string `json:"measure"`
	Bytes   uint64 `json:"bytes"`
	Source  string `json:"source"`
}

type Unread struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

type Machine struct {
	Group  string   `json:"group"`
	OS     string   `json:"os"`
	Memory []Memory `json:"memory"`
	Unread []Unread `json:"unread,omitempty"`
}

type Process struct {
	Group      string   `json:"group"`
	ID         ID       `json:"id"`
	PPID       int      `json:"ppid"`
	Name       string   `json:"name"`
	Command    string   `json:"command"`
	ArgsMasked bool     `json:"args_masked"`
	Memory     []Memory `json:"memory"`
	Unread     []Unread `json:"unread,omitempty"`
}

type Listing struct {
	Group  string    `json:"group"`
	Rows   []Process `json:"rows"`
	Unread []Unread  `json:"unread,omitempty"`
}

// Rights reports capabilities observed for this caller. Access to another
// process can differ and is reported on that process.
type Rights struct {
	Group     string   `json:"group"`
	Machine   bool     `json:"machine"`
	Processes bool     `json:"processes"`
	Unread    []Unread `json:"unread,omitempty"`
}
