package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const maxDockerLogBytes = 128 << 10

var containerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

type containerSummary struct {
	ID     string
	Names  string
	Image  string
	State  string
	Status string
}

type dockerOutput struct {
	data      []byte
	truncated bool
}

func (b *dockerOutput) Write(p []byte) (int, error) {
	if n := len(b.data) + len(p) - maxDockerLogBytes; n > 0 {
		b.truncated = true
		if n >= len(b.data) {
			prefix := n - len(b.data)
			b.data = append(b.data[:0], p[prefix:]...)
			return len(p), nil
		}
		copy(b.data, b.data[n:])
		b.data = b.data[:len(b.data)-n]
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

func (m *maintenance) containers(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	out := &dockerOutput{}
	if r.URL.Path == "/api/v1/containers" {
		cmd := dockerCommand(ctx, "ps", "--all", "--no-trunc", "--format", "{{json .}}")
		cmd.Stdout = out
		if err := cmd.Run(); err != nil {
			maintenanceError(w, errors.New("Docker 服务不可用"))
			return
		}
		if out.truncated {
			maintenanceError(w, errors.New("容器列表超出工作台显示上限，请在 1Panel 查看"))
			return
		}
		containers := make([]containerSummary, 0)
		for _, line := range strings.Split(string(out.data), "\n") {
			var entry containerSummary
			if json.Unmarshal([]byte(line), &entry) == nil && containerID.MatchString(entry.ID) {
				containers = append(containers, entry)
			}
		}
		maintenanceJSON(w, containers)
		return
	}
	id := r.URL.Query().Get("id")
	if !containerID.MatchString(id) {
		maintenanceError(w, errors.New("无效的容器编号"))
		return
	}
	cmd := dockerCommand(ctx, "logs", "--timestamps", "--tail", "200", "--", id)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		maintenanceError(w, errors.New("容器日志不可用。请检查容器是否仍存在，以及日志驱动是否支持读取"))
		return
	}
	data := string(out.data)
	if out.truncated {
		// Omit the first partial line, which could contain credentials without a field name.
		_, data, _ = strings.Cut(data, "\n")
	}
	lines := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	for i, line := range lines {
		lines[i] = scrubLog(line)
	}
	maintenanceJSON(w, struct {
		Text      string `json:"text"`
		Truncated bool   `json:"truncated"`
	}{strings.Join(lines, "\n"), out.truncated})
}
