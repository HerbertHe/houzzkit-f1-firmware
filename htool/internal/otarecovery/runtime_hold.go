package otarecovery

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

const RuntimeContainerLimit = 256
const runtimeHoldMaxBytes = 24 << 10

const RuntimeHoldPath = "/etc/htool/ota-runtime-hold.json"
const RuntimeCleanupPath = "/etc/htool/ota-runtime-cleanup.json"
const RuntimeReasonMount = "mount"

type DockerReferences struct {
	Digest     string
	Containers []string `json:",omitempty"`
	Paths      map[string]string
}

type RuntimeHold struct {
	Deployment uint64   `json:"deployment"`
	Retained   []uint64 `json:"retained"`
	Reason     string   `json:"reason"`
	DataSource uint64   `json:"data_source,omitempty"`
	Running    []string `json:"running,omitempty"`
	Manual     bool     `json:"manual,omitempty"`
	Recovered  bool     `json:"recovered,omitempty"`
}

func ReadRuntimeHold(root, path string) (RuntimeHold, error) {
	var state RuntimeHold
	f, err := os.OpenFile(filepath.Join(root, path), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return state, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return state, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > runtimeHoldMaxBytes {
		return state, errors.New("unsafe OTA runtime recovery record")
	}
	raw, err := io.ReadAll(io.LimitReader(f, runtimeHoldMaxBytes+1))
	if err != nil {
		return state, err
	}
	if len(raw) > runtimeHoldMaxBytes || json.Unmarshal(raw, &state) != nil || state.Validate() != nil {
		return RuntimeHold{}, errors.New("invalid OTA runtime recovery record")
	}
	return state, nil
}

func (s RuntimeHold) Validate() error {
	if s.Deployment == 0 || len(s.Retained) == 0 || len(s.Retained) > 16 || stringsInvalidReason(s.Reason) {
		return errors.New("missing OTA runtime recovery metadata")
	}
	for i, id := range s.Retained {
		if id == 0 || id >= s.Deployment || (i > 0 && s.Retained[i-1] >= id) {
			return errors.New("invalid retained OTA deployment")
		}
	}
	if s.Reason == "docker-root" && !s.Protects(s.DataSource) || s.Reason != "docker-root" && s.DataSource != 0 {
		return errors.New("invalid Docker recovery source deployment")
	}
	if s.Reason == RuntimeReasonMount && (!s.Recovered || len(s.Running) != 0) {
		return errors.New("invalid mount-only cleanup record")
	}
	if len(s.Running) > RuntimeContainerLimit {
		return errors.New("too many containers in runtime recovery")
	}
	for _, id := range s.Running {
		if len(id) != 64 {
			return errors.New("invalid container recovery ID")
		}
		if _, err := hex.DecodeString(id); err != nil {
			return errors.New("invalid container recovery ID")
		}
	}

	return nil
}

func stringsInvalidReason(reason string) bool {
	switch reason {
	case "ssd", "config", "inventory", "docker-root", RuntimeReasonMount:
		return false
	}
	return true
}

func (s RuntimeHold) Protects(id uint64) bool { return slices.Contains(s.Retained, id) }

// CleanupRevision binds the authorization to the exact list being deleted,
// including additions made by OTA finalization under the same deployment ID.
func (s RuntimeHold) CleanupRevision() string {
	hash := sha256.New()
	fmt.Fprintln(hash, s.Deployment)
	for _, id := range s.Retained {
		fmt.Fprintln(hash, id)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

const PausedRuntimeName = "paused-runtime.json"

type PausedRuntime struct {
	Units, Containers []string
	RestartDocker     bool `json:",omitempty"`
}

// RetainsDeployment checks both phases of runtime repair before automatic
// cleanup. Recovery reads these records from the confirmed deployment on disk.
func RetainsDeployment(root string, confirmed, obsolete uint64) (bool, error) {
	retained := false
	for _, path := range []string{RuntimeHoldPath, RuntimeCleanupPath} {
		record, err := ReadRuntimeHold(root, path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if record.Deployment != confirmed {
			return false, fmt.Errorf("OTA runtime record %s does not match confirmed deployment %d", path, confirmed)
		}
		retained = retained || record.Protects(obsolete)
	}
	return retained, nil
}
