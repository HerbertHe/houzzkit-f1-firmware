package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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

const managedDockerRoot = "/userdata/docker"

func dockerSettingsDelta(defaults, current map[string]any) (map[string]any, error) {
	delta, _, err := planDockerSettings(defaults, current)
	return delta, err
}

func dockerLogDriver(settings map[string]any) string {
	if value, exists := settings["log-driver"]; exists {
		driver, _ := value.(string)
		return driver
	}
	return "json-file"
}

func dockerLoggingOptions(settings map[string]any) (map[string]any, error) {
	value, present := settings["log-opts"]
	if !present {
		return nil, nil
	}
	options, ok := value.(map[string]any)
	if !ok || options == nil {
		return nil, errors.New("Docker log-opts 必须是 JSON 对象")
	}
	for option, value := range options {
		if _, ok := value.(string); !ok {
			return nil, fmt.Errorf("Docker 日志选项 %q 必须使用字符串", option)
		}
	}
	return options, nil
}

func planDockerSettings(defaults, current map[string]any) (map[string]any, []string, error) {
	if current["data-root"] != managedDockerRoot {
		return nil, nil, errors.New("OTA 要求 Docker data-root 为 /userdata/docker")
	}
	delta := make(map[string]any)
	var repaired []string
	mergeLogging := dockerLogDriver(defaults) == "json-file" && dockerLogDriver(current) == "json-file"
	if mergeLogging {
		baseOptions, err := dockerLoggingOptions(defaults)
		if err != nil {
			return nil, nil, err
		}
		options, err := dockerLoggingOptions(current)
		if err != nil {
			return nil, nil, err
		}
		overrides := make(map[string]any)
		for key, value := range options {
			if value != baseOptions[key] {
				overrides[key] = value
			}
		}
		if len(overrides) != 0 {
			delta["log-opts"] = overrides
		}
		for key := range baseOptions {
			if _, exists := options[key]; !exists {
				repaired = append(repaired, "log-opts")
				break
			}
		}
		if _, exists := current["log-opts"]; !exists && len(baseOptions) == 0 && baseOptions != nil {
			repaired = append(repaired, "log-opts")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(current)) {
		if key == "log-opts" && mergeLogging {
			continue
		}
		value := current[key]
		if value == nil {
			return nil, nil, errors.New("Docker 配置不可包含 null 值")
		}
		if reflect.DeepEqual(value, defaults[key]) {
			continue
		}
		if !replayDockerKeys[key] {
			return nil, nil, fmt.Errorf("OTA 无法保留 Docker 配置项 %q", key)
		}
		delta[key] = value
	}
	for _, key := range slices.Sorted(maps.Keys(defaults)) {
		if key == "log-opts" && mergeLogging {
			continue
		}
		if _, exists := current[key]; exists {
			continue
		}
		if key == "log-driver" || key == "log-opts" {
			// Inherit the candidate firmware's logging defaults for a missing key.
			repaired = append(repaired, key)
			continue
		}
		if !replayDockerKeys[key] {
			return nil, nil, fmt.Errorf("OTA 无法保留 Docker 默认配置项 %q 的删除", key)
		}
		delta[key] = nil
	}
	raw, err := json.Marshal(delta)
	if err != nil || len(raw) > 64<<10 {
		return nil, nil, errors.New("Docker 配置检查点过大或无效")
	}
	slices.Sort(repaired)
	return delta, repaired, nil
}

func dockerOTAChanges(etc string) (map[string]any, error) {
	delta, _, err := planDockerOTASettings(etc)
	return delta, err
}

func planDockerOTASettings(etc string) (map[string]any, []string, error) {
	defaults, err := readDockerOTASettings(filepath.Join(etc, otaDockerDefaults))
	if err != nil {
		return nil, nil, fmt.Errorf("无法读取固件 Docker 配置基线: %w", err)
	}
	current, err := readDockerOTASettings(filepath.Join(etc, dockerDaemonSettings))
	if err != nil {
		return nil, nil, fmt.Errorf("无法读取当前 Docker 配置: %w", err)
	}
	return planDockerSettings(defaults, current)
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
	settings, err = mergeDockerOTASettings(settings, delta)
	if err != nil {
		return err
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

func mergeDockerOTASettings(defaults, delta map[string]any) (map[string]any, error) {
	if defaults["data-root"] != managedDockerRoot {
		return nil, errors.New("新固件 Docker 数据路径错误")
	}
	settings := maps.Clone(defaults)
	for key, value := range delta {
		if !replayDockerKeys[key] {
			return nil, errors.New("Docker 配置检查点包含不受支持的项")
		}
		if key == "log-opts" && dockerLogDriver(defaults) == "json-file" {
			base, err := dockerLoggingOptions(defaults)
			if err != nil {
				return nil, err
			}
			overrides, err := dockerLoggingOptions(delta)
			if err != nil {
				return nil, err
			}
			options := make(map[string]any)
			maps.Copy(options, base)
			maps.Copy(options, overrides)
			settings[key] = options
		} else if value == nil {
			delete(settings, key)
		} else {
			settings[key] = value
		}
	}
	return settings, nil
}
