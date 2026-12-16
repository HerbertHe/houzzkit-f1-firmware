package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

const runtimeHoldCondition = "ConditionPathExists=!" + otarecovery.RuntimeHoldPath

var otaRuntimeGatedUnits = []string{"docker.service", "docker.socket", "containerd.service", "1panel.service", "1panel-core.service", "1panel-agent.service", "htool-ota-panel.service"}

func inspectDirectoryRuntime(ctx context.Context) (reason string, manual bool, err error) {
	if hold, err := otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeHoldPath); err == nil {
		return hold.Reason, hold.Manual, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	if _, err := otarecovery.ReadRuntimeHold("/", otarecovery.RuntimeCleanupPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	// Identify the active legacy store before checking its other dependencies.
	// An unavailable SSD or an unverified bind must not hide the adoption step.
	dockerRunning := runningServiceProcess(ctx, "docker.service", "dockerd") != ""
	var root []byte
	var rootErr error
	if dockerRunning {
		root, rootErr = docker(ctx, "info", "--format", "{{.DockerRootDir}}")
		if rootErr == nil && strings.TrimSpace(string(root)) == "/var/lib/docker" {
			return "docker-root", true, nil
		}
	}
	if resetPending(sharedIdentityRoot + "/ota-apps-ssd") {
		mounts, err := readResetMounts(ctx, "--task", "1")
		if err != nil {
			return "inventory", true, nil
		}
		if _, err := otaAppsSSDMount(ctx, mounts); err != nil {
			return "ssd", true, nil
		}
	}
	if err := ssdRuntimeAllowed(); err != nil {
		if state, readErr := readSSDMigration(); readErr == nil && state.State == "active" {
			// The absent disk does not permit a complete inventory. Recheck its
			// storage and configuration before resuming the container runtime.
			return "ssd", true, nil
		}
		return "inventory", true, nil
	}
	if !dockerRunning || rootErr != nil || strings.TrimSpace(string(root)) != managedDockerRoot ||
		containerdRoot(ctx) != "/userdata/containerd" {
		return "inventory", true, nil
	}
	if err := checkDockerOTAMounts(ctx); err != nil {
		return "inventory", true, nil
	}
	if err := verifyLiveDockerConfigSource(ctx); err != nil {
		return "config", true, nil
	}
	if _, err := dockerOTAChanges("/etc"); err != nil {
		return "config", true, nil
	}
	return "", false, nil
}

func writeCandidateRuntimeHold(root, oldRoot string, oldID, newID uint64, reason string, manual bool) error {
	state := otarecovery.RuntimeHold{Deployment: newID, Retained: []uint64{oldID}, Reason: reason, Manual: manual}
	if prior, err := otarecovery.ReadRuntimeHold(oldRoot, otarecovery.RuntimeHoldPath); err == nil {
		if prior.Deployment != oldID {
			return errors.New("运行时恢复记录与当前部署不符")
		}
		state.Retained = append(state.Retained, prior.Retained...)
		state.Manual = state.Manual || prior.Manual
		state.DataSource = prior.DataSource
		state.Running = prior.Running
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(state.Running) == 0 && oldRoot == "/" && reason != "ssd" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if runningServiceProcess(ctx, "docker.service", "dockerd") != "" {
			if raw, err := docker(ctx, "ps", "-q", "--no-trunc"); err == nil {
				state.Running = strings.Fields(string(raw))
				if len(state.Running) > otarecovery.RuntimeContainerLimit {
					return errors.New("容器恢复清单超过上限")
				}
			}
		}
	}

	if pending, err := otarecovery.ReadRuntimeHold(oldRoot, otarecovery.RuntimeCleanupPath); err == nil {
		if pending.Deployment != oldID {
			return errors.New("容器清理记录与当前部署不符")
		}
		state.Retained = append(state.Retained, pending.Retained...)
		if !pending.Recovered {
			state.Running = append(state.Running, pending.Running...)
			slices.Sort(state.Running)
			state.Running = slices.Compact(state.Running)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if reason == "docker-root" && state.DataSource == 0 {
		state.DataSource = oldID
	}
	slices.Sort(state.Retained)
	state.Retained = slices.Compact(state.Retained)
	if err := state.Validate(); err != nil {
		return err
	}
	for _, unit := range otaRuntimeGatedUnits {
		p := filepath.Join(root, "usr/lib/systemd/system", unit+".d", "65-houzzkit-ota-runtime.conf")
		if err := trustedIdentityRecord(p, false); err != nil {
			return errors.New("目标固件未提供完整的容器服务暂停保护")
		}
		raw, err := os.ReadFile(p)
		if err != nil || strings.TrimSpace(string(raw)) != "[Unit]\n"+runtimeHoldCondition {
			return errors.New("目标固件的容器服务暂停保护不匹配")
		}
		// An administrator-created replacement unit or reset of conditions
		// must be handled explicitly rather than bypassing the runtime gate.
		if _, err := os.Lstat(filepath.Join(root, "etc/systemd/system", unit)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("目标固件存在自定义容器服务单元")
		}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(root, otarecovery.RuntimeHoldPath), raw)
}

func carryOTARuntimeCleanup(root, oldRoot string, oldID, newID uint64) error {
	record, err := otarecovery.ReadRuntimeHold(oldRoot, otarecovery.RuntimeCleanupPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if record.Deployment != oldID {
		return errors.New("容器清理记录与当前部署不符")
	}
	record.Deployment = newID
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(root, otarecovery.RuntimeCleanupPath), raw)
}

func directoryRuntimeReport() error {
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	reason, manual, err := inspectDirectoryRuntime(ctx)
	if err != nil {
		return err
	}
	h := sha256.New()
	for _, path := range []string{"/etc/" + dockerDaemonSettings, ssdBindingPath(), sharedIdentityRoot + "/ota-apps-ssd", otarecovery.RuntimeHoldPath, otarecovery.RuntimeCleanupPath} {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() <= 64<<10 {
			if raw, err := os.ReadFile(path); err == nil {
				fmt.Fprintf(h, "%q %x\n", path, sha256.Sum256(raw))
			}
		}
	}
	if runningServiceProcess(ctx, "docker.service", "dockerd") != "" {
		if raw, err := docker(ctx, "ps", "-aq", "--no-trunc"); err == nil {
			ids := strings.Fields(string(raw))
			slices.Sort(ids)
			fmt.Fprintf(h, "%v", ids)
		}
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Reason   string `json:"reason"`
		Manual   bool   `json:"manual"`
		Revision string `json:"revision"`
	}{reason, manual, fmt.Sprintf("%x", h.Sum(nil))})
}
