package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
)

const otaDockerDefaults = "htool/ota-docker-defaults.json"
const dockerDaemonSettings = "docker/daemon.json"
const otaDockerCheckpoint = "/userdata/.houzzkit-ota-control/docker-settings.json"

var replayDockerKeys = map[string]bool{
	"registry-mirrors": true, "proxies": true, "dns": true, "dns-opts": true,
	"dns-search": true, "default-address-pools": true, "bip": true, "bip6": true,
	"log-opts": true,
}

func readDockerOTASettings(path string) (map[string]any, error) {
	if err := trustedIdentityRecord(path, false); err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, errors.New("Docker 配置路径必须是本机常规文件")
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() > 64<<10 {
		return nil, errors.New("Docker 配置文件不可读或过大")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var settings map[string]any
	if json.Unmarshal(raw, &settings) != nil || settings == nil {
		return nil, errors.New("Docker 配置必须是有效的 JSON 对象")
	}
	return settings, nil
}

func dockerSettingsDelta(defaults, current map[string]any) (map[string]any, error) {
	if current["data-root"] != "/userdata/docker" {
		return nil, errors.New("OTA 要求 Docker data-root 为 /userdata/docker")
	}
	delta := make(map[string]any)
	for key, value := range current {
		if value == nil {
			return nil, errors.New("Docker 配置不可包含 null 值")
		}
		if reflect.DeepEqual(value, defaults[key]) {
			continue
		}
		if !replayDockerKeys[key] {
			return nil, fmt.Errorf("OTA 无法保留 Docker 配置项 %q", key)
		}
		delta[key] = value
	}
	for key := range defaults {
		if _, exists := current[key]; exists {
			continue
		}
		if !replayDockerKeys[key] {
			return nil, fmt.Errorf("OTA 无法保留 Docker 默认配置项 %q 的删除", key)
		}
		delta[key] = nil
	}
	raw, err := json.Marshal(delta)
	if err != nil || len(raw) > 64<<10 {
		return nil, errors.New("Docker 配置检查点过大或无效")
	}
	return delta, nil
}

func dockerOTAChanges(etc string) (map[string]any, error) {
	defaults, err := readDockerOTASettings(filepath.Join(etc, otaDockerDefaults))
	if err != nil {
		return nil, fmt.Errorf("无法读取固件 Docker 配置基线: %w", err)
	}
	current, err := readDockerOTASettings(filepath.Join(etc, dockerDaemonSettings))
	if err != nil {
		return nil, fmt.Errorf("无法读取当前 Docker 配置: %w", err)
	}
	return dockerSettingsDelta(defaults, current)
}

func restoreDockerOTASettings(etc string) error {
	if err := trustedIdentityRecord(otaDockerCheckpoint, true); err != nil {
		return err
	}
	delta, err := readDockerOTASettings(otaDockerCheckpoint)
	if err != nil {
		return err
	}
	target := filepath.Join(etc, dockerDaemonSettings)
	settings, err := readDockerOTASettings(target)
	if err != nil {
		return err
	}
	if settings["data-root"] != "/userdata/docker" {
		return errors.New("新固件 Docker 数据路径错误")
	}
	for key, value := range delta {
		if !replayDockerKeys[key] {
			return errors.New("Docker 配置检查点包含不受支持的项")
		}
		if value == nil {
			delete(settings, key)
		} else {
			settings[key] = value
		}
	}
	if len(delta) == 0 {
		return nil
	}
	raw, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(target, append(raw, '\n'))
}
