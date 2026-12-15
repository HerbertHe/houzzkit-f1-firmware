package otarecovery

import (
	"encoding/hex"
	"encoding/json"
	"errors"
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

type RuntimeHold struct {
	Deployment uint64   `json:"deployment"`
	Retained   []uint64 `json:"retained"`
	Reason     string   `json:"reason"`
	DataSource uint64   `json:"data_source,omitempty"`
	Running    []string `json:"running,omitempty"`
	Manual     bool     `json:"manual,omitempty"`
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
	case "ssd", "config", "inventory", "docker-root":
		return false
	}
	return true
}

func (s RuntimeHold) Protects(id uint64) bool { return slices.Contains(s.Retained, id) }
