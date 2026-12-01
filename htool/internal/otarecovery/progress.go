package otarecovery

import "time"

const ProgressFile = "/userdata/.houzzkit-ota-control/progress.json"

// Progress is observability only. The boot records and transaction journal
// remain authoritative for writing and confirming an update.
type Progress struct {
	Version string    `json:"version,omitempty"`
	Phase   string    `json:"phase"`
	Bytes   uint64    `json:"bytes,omitempty"`
	Total   uint64    `json:"total,omitempty"`
	Detail  string    `json:"detail,omitempty"`
	Updated time.Time `json:"updated"`
	BootID  string    `json:"boot_id,omitempty"`
	Process int       `json:"process,omitempty"`
}
