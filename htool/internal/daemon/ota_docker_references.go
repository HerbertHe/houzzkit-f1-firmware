package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

// Docker's live inspect is authoritative for references. This fingerprint only
// proves its persistent inputs did not change between inspection and shutdown.
func dockerReferenceDigest(ctx context.Context, root, settings string) (string, error) {
	hash := sha256.New()
	add := func(name string, data []byte) {
		fmt.Fprintf(hash, "%d:%s%d:", len(name), name, len(data))
		hash.Write(data)
	}
	read := func(path string, limit int64) ([]byte, error) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > limit {
			return nil, fmt.Errorf("无法核对 Docker 元数据 %s", filepath.Base(path))
		}
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil || int64(len(data)) > limit {
			return nil, fmt.Errorf("无法读取 Docker 元数据 %s", filepath.Base(path))
		}
		return data, nil
	}
	if settings != "" {
		raw, err := read(settings, 64<<10)
		if err != nil {
			return "", err
		}
		add("daemon.json", raw)
	}
	for _, name := range []string{"containers", "volumes"} {
		dir := filepath.Join(root, name)
		if !realDirectory(dir) {
			return "", fmt.Errorf("无法确认 Docker %s 目录", name)
		}
		info, err := os.Stat(dir)
		if err != nil {
			return "", err
		}
		// Even a short-lived container that is created and removed between
		// samples changes the parent directory. Shutdown only rewrites files
		// inside each existing container directory.
		add(name, []byte(info.ModTime().UTC().Format(time.RFC3339Nano)))
		entries, err := os.ReadDir(dir)
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			key := name + "/" + entry.Name()
			path := filepath.Join(dir, entry.Name())
			if entry.Type()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("无法核对 Docker 元数据目录中的符号链接 %s", key)
			}
			switch {
			case name == "containers" && entry.IsDir():
				host, err := read(filepath.Join(path, "hostconfig.json"), 4<<20)
				if err != nil {
					return "", err
				}
				var hostConfig struct{ AutoRemove bool }
				if json.Unmarshal(host, &hostConfig) != nil || hostConfig.AutoRemove {
					return "", errors.New("存在自动删除容器或无法核对其配置，请先结束这类容器任务")
				}
				add(key+"/hostconfig.json", host)
				metadata, err := read(filepath.Join(path, "config.v2.json"), 4<<20)
				if err != nil {
					return "", err
				}
				// Exclude process state and the driver's transient mount ID.
				var config struct {
					Config      json.RawMessage
					MountPoints map[string]map[string]json.RawMessage
				}
				if json.Unmarshal(metadata, &config) != nil || len(config.Config) == 0 {
					return "", errors.New("无法识别 Docker 容器元数据格式")
				}
				for _, point := range config.MountPoints {
					delete(point, "ID")
				}
				normalized, err := json.Marshal(config)
				if err != nil {
					return "", err
				}
				add(key+"/config.v2.json", normalized)
			case name == "volumes" && entry.Name() == "metadata.db":
				data, err := read(path, 64<<20)
				if err != nil {
					return "", err
				}
				add(key, data)
			case name == "volumes" && entry.IsDir():
				data, err := read(filepath.Join(path, "opts.json"), 1<<20)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return "", err
				}
				add(key, data)
			}
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func reportOTADockerReferences(ctx context.Context, action string) error {
	if err := checkOTARuntimeStorage(ctx); err != nil {
		return err
	}
	settings := "/etc/" + dockerDaemonSettings
	automatic := action == "ota-docker-store-digest" || action == "ota-docker-store-snapshot"
	if automatic {
		settings = ""
	}
	digest, err := dockerReferenceDigest(ctx, managedDockerRoot, settings)
	if err != nil {
		return err
	}
	if action == "ota-docker-store-digest" || action == "ota-docker-reference-digest" {
		var paths map[string]string
		if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&paths); err != nil {
			return errors.New("无法读取先前核对的宿主路径")
		}
		if err := verifyDockerReferencePaths(paths); err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, digest)
		return nil
	}
	paths := make(map[string]string)
	// Backup reports unsupported host sources separately. Those paths do not
	// prevent fencing the daemon or exporting the covered files.
	if action != "check-docker-backup" {
		// Automatic retirement needs the pre-upgrade paths of dormant projects
		// too. An incomplete project scan defers retirement, never installation.
		if err := verifyOTARuntimeReferences(ctx, automatic, func(path string) error {
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			paths[path] = resolved
			return nil
		}); err != nil {
			return err
		}
	}
	snapshot := otarecovery.DockerReferences{Digest: digest, Paths: paths}
	if automatic {
		return json.NewEncoder(os.Stdout).Encode(snapshot)
	}
	mode, err := docker(ctx, "info", "--format", "{{.LiveRestoreEnabled}} {{.Swarm.LocalNodeState}}")
	if err != nil || strings.TrimSpace(string(mode)) != "false inactive" {
		return errors.New("维护前需关闭 Docker live-restore 和 Swarm")
	}
	running, err := docker(ctx, "ps", "-q", "--no-trunc")
	if err != nil {
		return errors.New("无法保存正在运行的容器清单")
	}
	snapshot.Containers = strings.Fields(string(running))
	return json.NewEncoder(os.Stdout).Encode(snapshot)
}

func verifyDockerReferencePaths(paths map[string]string) error {
	for path, before := range paths {
		after, err := filepath.EvalSymlinks(path)
		if err != nil || before != after || mountedUnder(after, "/run/houzzkit/sysroot/deployments") ||
			mountedUnder(after, "/boot/deployments") {
			return fmt.Errorf("容器引用的宿主路径 %q 已变化", path)
		}
	}
	return nil
}
