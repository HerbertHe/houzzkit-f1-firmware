package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type cleanupDockerUsage struct {
	Title  string  `json:"title"`
	Bytes  *uint64 `json:"bytes,omitempty"`
	Detail string  `json:"detail,omitempty"`
}

func dockerSizedBytes(size string) *uint64 {
	i := strings.IndexFunc(size, func(r rune) bool { return r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' })
	if i < 0 {
		return nil
	}
	scale, ok := map[string]float64{"B": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "PB": 1e15}[strings.ToUpper(size[i:])]
	value, err := strconv.ParseFloat(strings.TrimSpace(size[:i]), 64)
	if !ok || err != nil || value < 0 || value*scale >= float64(^uint64(0)) {
		return nil
	}
	n := uint64(value * scale)
	return &n
}

func parseCleanupDockerUsage(raw []byte) ([]cleanupDockerUsage, error) {
	out := make([]cleanupDockerUsage, 0, 4)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	for {
		var row struct{ Type, TotalCount, Active, Size string }
		err := decoder.Decode(&row)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		name := map[string]string{"Images": "镜像", "Containers": "容器可写层", "Local Volumes": "本地卷", "Build Cache": "构建缓存"}[row.Type]
		if name == "" {
			continue
		}
		item := cleanupDockerUsage{Title: name, Bytes: dockerSizedBytes(row.Size)}
		if total, err := strconv.Atoi(row.TotalCount); err == nil && total >= 0 {
			item.Detail = strconv.Itoa(total) + " 项"
			if active, err := strconv.Atoi(row.Active); row.Type == "Containers" && err == nil && active >= 0 && active <= total {
				item.Detail += "，其中 " + strconv.Itoa(total-active) + " 个未运行"
			}
		}
		out = append(out, item)
	}
}

func cleanupDockerLogs(ctx context.Context) *uint64 {
	const root = managedDockerRoot + "/containers"
	if !realDirectory(root) {
		return nil
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var total uint64
	for _, dir := range dirs {
		if ctx.Err() != nil {
			return nil
		}
		id := dir.Name()
		if !dir.IsDir() || len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" {
			continue
		}
		path := filepath.Join(root, id)
		files, err := os.ReadDir(path)
		if err != nil {
			return nil
		}
		name := id + "-json.log"
		for _, file := range files {
			if file.Name() != name && !strings.HasPrefix(file.Name(), name+".") {
				continue
			}
			size := allocatedCleanupFile(filepath.Join(path, file.Name()))
			if size == nil {
				// A concurrent rotation or inaccessible file makes the
				// total uncertain, even if the other files were readable.
				return nil
			}
			total += *size
		}
	}
	return &total
}

func (m *maintenance) serveCleanupDockerUsage(w http.ResponseWriter, r *http.Request) {
	unlock, err := m.lockData()
	if err != nil {
		maintenanceError(w, err)
		return
	}
	defer unlock()
	if pendingOTAOrRestore(m.dir) {
		maintenanceError(w, errMaintenanceBusy)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if runningServiceProcess(ctx, "docker.service", "dockerd") == "" {
		maintenanceError(w, errors.New("Docker 尚未运行，暂时无法统计占用"))
		return
	}
	raw, err := docker(ctx, "system", "df", "--format", "json")
	if err != nil {
		maintenanceError(w, errors.New("读取 Docker 统计失败或超时"))
		return
	}
	rows, err := parseCleanupDockerUsage(raw)
	if err != nil || len(rows) == 0 {
		maintenanceError(w, errors.New("无法识别 Docker 空间统计"))
		return
	}
	logs := cleanupDockerUsage{Title: "容器 JSON 日志", Detail: "包含设备上的已轮转文件。"}
	if root, err := docker(ctx, "info", "--format", "{{.DockerRootDir}}"); err == nil && strings.TrimSpace(string(root)) == managedDockerRoot {
		if err := checkOTARuntimeStorage(ctx); err == nil {
			logs.Bytes = cleanupDockerLogs(ctx)
		}
	}
	maintenanceJSON(w, append(rows, logs))
}
