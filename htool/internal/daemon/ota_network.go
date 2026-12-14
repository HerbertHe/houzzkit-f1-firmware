package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const otaNetworkDefaults = "htool/ota-network-defaults.json"
const maxNetworkFile = 64 << 10
const maxNetworkCheckpoint = 1 << 20

var networkPatterns = []string{
	"netplan/*.yaml",
	"systemd/network/*.network", "systemd/network/*.netdev", "systemd/network/*.link",
	"systemd/network/*.network.d/*.conf", "systemd/network/*.netdev.d/*.conf", "systemd/network/*.link.d/*.conf",
	"systemd/resolved.conf", "systemd/resolved.conf.d/*.conf",
}

var firewallPatterns = []string{
	"default/ufw", "ufw/ufw.conf", "ufw/*.rules",
	"firewalld/firewalld.conf", "firewalld/*.xml", "firewalld/*/*.xml",
	"iptables/rules.v4", "iptables/rules.v6",
	"nftables.conf", "nftables.d/*.nft",
}

func allowedNetworkPath(rel string) bool {
	return matchesConfigPath(rel, networkPatterns)
}

func matchesConfigPath(rel string, patterns []string) bool {
	if rel == "." || !filepath.IsLocal(rel) || filepath.Clean(rel) != rel {
		return false
	}
	for _, pattern := range patterns {
		if ok, _ := filepath.Match(pattern, rel); ok {
			return true
		}
	}
	return false
}

type otaNetworkFile struct {
	Data []byte
	Mode os.FileMode
}

func networkChanges(etc string) (map[string]*otaNetworkFile, error) {
	dns, err := os.Readlink(filepath.Join(etc, "resolv.conf"))
	if !filepath.IsAbs(dns) {
		dns = filepath.Join("/etc", dns)
	}
	if err != nil || filepath.Clean(dns) != "/run/systemd/resolve/stub-resolv.conf" {
		return nil, errors.New("自定义 /etc/resolv.conf 不能在线回放，请在 Netplan 或 systemd-resolved 中配置 DNS")
	}
	stock := filepath.Join(etc, otaNetworkDefaults)
	if err := trustedIdentityRecord(stock, false); err != nil {
		return nil, errors.New("固件缺少受支持的 OTA 网络配置基线")
	}
	info, err := os.Lstat(stock)
	if err != nil || info.Size() > maxNetworkCheckpoint {
		return nil, errors.New("invalid OTA network defaults file")
	}
	raw, err := os.ReadFile(stock)
	if err != nil {
		return nil, err
	}
	var defaults map[string]string
	if err := json.Unmarshal(raw, &defaults); err != nil || defaults == nil {
		return nil, errors.New("invalid OTA network defaults")
	}
	if err := checkOTAFirewallFiles(etc, defaults); err != nil {
		return nil, err
	}
	delta := make(map[string]*otaNetworkFile)
	for rel, sum := range defaults {
		if _, err := hex.DecodeString(sum); (!allowedNetworkPath(rel) && !matchesConfigPath(rel, firewallPatterns)) ||
			len(sum) != 64 || err != nil {
			return nil, errors.New("invalid OTA network defaults entry")
		}
		if !allowedNetworkPath(rel) {
			continue
		}
		delta[rel] = nil // A missing stock file is an administrator deletion.
	}
	total := 0
	for _, pattern := range networkPatterns {
		matches, err := filepath.Glob(filepath.Join(etc, pattern))
		if err != nil {
			return nil, err
		}
		for _, path := range matches {
			rel, err := filepath.Rel(etc, path)
			if err != nil || !allowedNetworkPath(rel) {
				return nil, errors.New("invalid managed network path")
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil || resolved != path || trustedIdentityRecord(path, false) != nil {
				return nil, fmt.Errorf("不支持的网络配置文件 %s", rel)
			}
			info, err := os.Lstat(path)
			if err != nil || info.Size() > maxNetworkFile || !validNetworkMode(info.Mode().Perm()) {
				return nil, fmt.Errorf("网络配置文件的大小或权限不符合要求 %s", rel)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(data)
			if defaults[rel] == hex.EncodeToString(sum[:]) {
				delete(delta, rel)
				continue
			}
			total += len(data)
			if total > maxNetworkCheckpoint/2 {
				return nil, errors.New("OTA 网络配置超出受管范围")
			}
			delta[rel] = &otaNetworkFile{Data: data, Mode: info.Mode().Perm()}
		}
	}
	if len(delta) > 256 {
		return nil, errors.New("OTA 网络配置文件数量超出受管范围")
	}
	return delta, nil
}

func checkOTAFirewallFiles(etc string, defaults map[string]string) error {
	var changes []error
	seen := make(map[string]bool)
	for _, pattern := range firewallPatterns {
		paths, err := filepath.Glob(filepath.Join(etc, pattern))
		if err != nil {
			return err
		}
		for _, path := range paths {
			rel, err := filepath.Rel(etc, path)
			if err != nil || !matchesConfigPath(rel, firewallPatterns) {
				return errors.New("无法核对防火墙配置路径")
			}
			seen[rel] = true
			file, err := os.Lstat(path)
			real, resolveErr := filepath.EvalSymlinks(path)
			if err != nil || resolveErr != nil || real != path || !file.Mode().IsRegular() || file.Size() > maxNetworkCheckpoint {
				changes = append(changes, fmt.Errorf("无法核对防火墙配置 /etc/%s", rel))
				continue
			}
			raw, err := os.ReadFile(path)
			sum := sha256.Sum256(raw)
			if err != nil || defaults[rel] != hex.EncodeToString(sum[:]) {
				changes = append(changes, fmt.Errorf("发现自定义防火墙配置 /etc/%s", rel))
			}
		}
	}
	for rel := range defaults {
		if matchesConfigPath(rel, firewallPatterns) && !seen[rel] {
			changes = append(changes, fmt.Errorf("已删除固件内置防火墙配置 /etc/%s", rel))
		}
	}
	if err := errors.Join(changes...); err != nil {
		return fmt.Errorf("OTA 已暂停，此固件不会迁移自定义防火墙规则。%w", err)
	}
	return nil
}

func validNetworkMode(mode os.FileMode) bool {
	return mode&^0644 == 0 && mode&0400 != 0
}

func restoreOTANetwork(etc, checkpoint string) error {
	if err := trustedIdentityRecord(checkpoint, false); err != nil {
		return err
	}
	info, err := os.Lstat(checkpoint)
	if err != nil || info.Mode().Perm() != 0600 || info.Size() > maxNetworkCheckpoint {
		return errors.New("invalid OTA network checkpoint")
	}
	raw, err := os.ReadFile(checkpoint)
	if err != nil {
		return err
	}
	var delta map[string]*otaNetworkFile
	if err := json.Unmarshal(raw, &delta); err != nil || delta == nil || len(delta) > 256 {
		return errors.New("invalid OTA network checkpoint")
	}
	for rel, file := range delta {
		if !allowedNetworkPath(rel) || file != nil && (len(file.Data) > maxNetworkFile || !validNetworkMode(file.Mode)) {
			return errors.New("invalid OTA network checkpoint entry")
		}
		target := filepath.Join(etc, rel)
		parent := filepath.Dir(target)
		var ancestors []string
		for dir := parent; dir != etc; dir = filepath.Dir(dir) {
			ancestors = append(ancestors, dir)
		}
		skip := false
		for i := len(ancestors) - 1; i >= 0; i-- {
			dir := ancestors[i]
			info, err := os.Lstat(dir)
			if errors.Is(err, os.ErrNotExist) {
				if file == nil {
					skip = true
					break
				}
				if err := os.Mkdir(dir, 0755); err != nil {
					return err
				}
				if err := syncDirectory(filepath.Dir(dir)); err != nil {
					return err
				}
			} else if err != nil || !info.IsDir() {
				return fmt.Errorf("invalid target network directory for %s", rel)
			}
		}
		if skip {
			continue
		}
		if info, err := os.Lstat(target); err == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("invalid target network file %s", rel)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if file == nil {
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := syncDirectory(parent); err != nil {
				return err
			}
			continue
		}
		if err := atomicWrite(target, file.Data); err != nil {
			return err
		}
		f, err := os.Open(target)
		if err != nil {
			return err
		}
		if err := errors.Join(f.Chmod(file.Mode), f.Sync(), f.Close()); err != nil {
			return err
		}
	}
	return nil
}
