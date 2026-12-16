package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

func prepareDirectoryIdentity(value, previous string) error {
	seq, err := strconv.ParseUint(value, 10, 64)
	if err != nil || seq == 0 || value != strconv.FormatUint(seq, 10) || os.Geteuid() != 0 {
		return errors.New("invalid directory OTA preparation request")
	}
	const deployments = "/run/houzzkit/sysroot/deployments"
	oldRoot := "/"
	if previous != "" {
		id, err := strconv.ParseUint(previous, 10, 64)
		if err != nil || id == 0 || id >= seq || strconv.FormatUint(id, 10) != previous {
			return errors.New("invalid recovery source deployment")
		}
		oldRoot = filepath.Join(deployments, previous)
		if resolved, err := filepath.EvalSymlinks(oldRoot); err != nil || resolved != oldRoot {
			return errors.New("invalid recovery source directory")
		}
	}
	oldEtc := filepath.Join(oldRoot, "etc")
	root := filepath.Join(deployments, ".candidate-"+value)
	if resetPending(sharedIdentityRoot + "/ota-apps-ssd") {
		if err := trustedIdentityRecord(filepath.Join(root, "usr/lib/systemd/system/docker.service.d/65-houzzkit-ota-runtime.conf"), false); err != nil {
			return errors.New("目标固件未提供已登记 SSD 应用目录的启动保护")
		}
	}
	if err := checkSSDDeploymentSupport(root); err != nil {
		return err
	}
	etc := filepath.Join(root, "etc")
	resolved, err := filepath.EvalSymlinks(etc)
	if err != nil || resolved != etc {
		return errors.New("unsafe directory OTA preparation target")
	}
	accountDir := filepath.Join(sharedIdentityRoot, "accounts")
	guard := filepath.Join(accountDir, "initialized.json")
	machine := filepath.Join(accountDir, "machine-id")
	for _, path := range []string{guard, machine} {
		if err := trustedIdentityRecord(path, true); err != nil {
			return err
		}
	}
	state, err := readJournal(guard)
	if err != nil || !state.Complete {
		return errors.New("directory OTA requires completed account setup")
	}
	machineID, err := os.ReadFile(machine)
	if err != nil || !validMachineID(machineID) {
		return errors.New("cannot verify persistent machine ID")
	}
	network, err := networkChanges(oldEtc)
	if err != nil {
		return err
	}
	reason := os.Getenv("HTOOL_OTA_RUNTIME_REASON")
	manual := os.Getenv("HTOOL_OTA_RUNTIME_MANUAL") == "true"
	oldIDText := os.Getenv("HTOOL_OTA_RUNTIME_PREVIOUS")
	if previous != "" {
		oldIDText = previous
		if hold, err := otarecovery.ReadRuntimeHold(oldRoot, otarecovery.RuntimeHoldPath); err == nil {
			reason, manual = hold.Reason, hold.Manual
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	docker, dockerErr := dockerOTAChanges(oldEtc)
	if reason == "" {
		switch {
		case previous != "":
			// The daemon configuration does not show where containers and volumes
			// point. Keep the predecessor until its application data is checked.
			reason, manual = "inventory", true
		case dockerErr != nil:
			return dockerErr
		}
	}
	if oldIDText != "" {
		oldID, err := strconv.ParseUint(oldIDText, 10, 64)
		if err != nil || oldID == 0 || oldID >= seq || strconv.FormatUint(oldID, 10) != oldIDText {
			return errors.New("invalid directory OTA runtime handover")
		}
		if reason != "" {
			if err := writeCandidateRuntimeHold(root, oldRoot, oldID, seq, reason, manual); err != nil {
				return err
			}
		} else if err := carryOTARuntimeCleanup(root, oldRoot, oldID, seq); err != nil {
			return err
		}
	} else if reason != "" {
		return errors.New("missing OTA runtime source deployment")
	}
	for _, db := range otaDatabases {
		if err := trustedIdentityRecord(filepath.Join(etc, db.name), false); err != nil {
			return err
		}
	}
	accounts, err := inspectOTAAccounts(oldEtc, state.Username)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Dir(otaDockerCheckpoint), ".identity-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for _, item := range []struct {
		path string
		data any
	}{
		{filepath.Join(dir, "accounts.json"), accounts},
		{filepath.Join(dir, "network.json"), network},
		{otaDockerCheckpoint, docker},
	} {
		raw, err := json.Marshal(item.data)
		if err != nil {
			return err
		}
		if err := atomicWrite(item.path, raw); err != nil {
			return err
		}
	}
	if err := restoreSetupAccounts(etc, filepath.Join(dir, "accounts.json"), machineID, state.Username); err != nil {
		return err
	}
	if err := restoreOTANetwork(etc, filepath.Join(dir, "network.json")); err != nil {
		return err
	}
	if dockerErr == nil {
		if err := restoreDockerOTASettings(etc); err != nil {
			return err
		}
	}
	// Offline web repair keeps application data and reinstalls the stock system.
	if previous != "" {
		return nil
	}
	if err := captureOTAPanel("/"); err != nil {
		return err
	}
	return restoreOTAPanel(root)
}
