package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

const maxLogBytes = 2 << 20
const maxLogAge = 14 * 24 * time.Hour

var errLogWindow = errors.New("仅保留该来源的最近日志")

type maintenanceEvent struct {
	Time    time.Time `json:"time"`
	Source  string    `json:"source"`
	Level   string    `json:"level"`
	Task    string    `json:"task,omitempty"`
	Boot    string    `json:"boot,omitempty"`
	Message string    `json:"message"`
}

type maintenanceLogs struct {
	dir string
	mu  sync.Mutex
}

var credentialLog = regexp.MustCompile("(?i)password|passwd|private.key|secret|token|authorization|cookie|api.?key|https?://[^/[:space:]]+@")

func scrubLog(message string) string {
	if credentialLog.MatchString(message) {
		return "[已隐藏包含凭据字段的内容]"
	}
	message = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\t' {
			return ' '
		}
		return r
	}, message)
	runes := []rune(message)
	if len(runes) > 1000 {
		return string(runes[:1000]) + "…"
	}
	return message
}

func (l *maintenanceLogs) add(source, level, task, message string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	file := filepath.Join(l.dir, source+".jsonl")
	entries := readManaged(file)
	now := time.Now().UTC()
	entries = append(entries, maintenanceEvent{Time: now, Source: source, Level: level, Task: task, Message: scrubLog(message)})
	_ = writeManaged(file, entries, now)
}

func readManaged(path string) []maintenanceEvent {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	var seq []maintenanceEvent
	s := bufio.NewScanner(file)
	for s.Scan() {
		var event maintenanceEvent
		if json.Unmarshal(s.Bytes(), &event) == nil {
			seq = append(seq, event)
		}
	}
	return seq
}

func writeManaged(path string, entries []maintenanceEvent, now time.Time) error {
	size := 0
	var lines [][]byte
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Time.Before(now.Add(-maxLogAge)) {
			continue
		}
		b, err := json.Marshal(entries[i])
		if err != nil {
			return err
		}
		size += len(b) + 1
		if size > maxLogBytes/2 {
			break
		}
		lines = append(lines, b)
	}
	var out bytes.Buffer
	for i := len(lines) - 1; i >= 0; i-- {
		out.Write(lines[i])
		out.WriteByte('\n')
	}
	return atomicWrite(path, out.Bytes())
}

type logFilter struct {
	Source, Level, Task, Boot string
	Start, End                time.Time
	Offset                    int
}

type logPage struct {
	Entries     []maintenanceEvent `json:"entries"`
	Next        int                `json:"next"`
	Unavailable []string           `json:"unavailable,omitempty"`
	Limited     []string           `json:"limited,omitempty"`
}

func (l *maintenanceLogs) query(ctx context.Context, f logFilter) (logPage, error) {
	page, err := l.logRows(ctx, f)
	if err != nil {
		return page, err
	}
	start := min(max(0, f.Offset), len(page.Entries))
	end := min(start+100, len(page.Entries))
	if end < len(page.Entries) {
		page.Next = end
	}
	page.Entries = page.Entries[start:end]
	return page, nil
}

func (l *maintenanceLogs) logRows(ctx context.Context, f logFilter) (logPage, error) {
	var page logPage
	rows := make([]maintenanceEvent, 0)
	add := func(source string, events []maintenanceEvent, err error) {
		if errors.Is(err, errLogWindow) {
			page.Limited = append(page.Limited, source)
		}
		if err != nil && err != errLogWindow {
			page.Unavailable = append(page.Unavailable, source)
		}
		rows = append(rows, events...)
	}
	if f.Source != "" && f.Source != "managed" && f.Source != "audit" && f.Source != "system" && f.Source != "apt" && f.Source != "boot" {
		return page, errors.New("invalid log source")
	}
	if f.Source == "" || f.Source == "managed" || f.Source == "audit" {
		l.mu.Lock()
		for _, source := range []string{"managed", "audit"} {
			if f.Source == "" || f.Source == source {
				path := filepath.Join(l.dir, source+".jsonl")
				entries := readManaged(path)
				for _, e := range entries {
					if time.Since(e.Time) <= maxLogAge {
						rows = append(rows, e)
					}
				}
			}
		}
		l.mu.Unlock()
	}
	if f.Source == "" || f.Source == "system" {
		data, err := journalEvents(ctx, f)
		add("system", data, err)
	}
	if f.Source == "" || f.Source == "apt" {
		data, err := aptEvents()
		add("apt", data, err)
	}
	if f.Source == "boot" || f.Source == "" {
		manager := hardwareManager{stateDir: "/var/lib/htoold-hardware"}
		reports, err := manager.loadReports()
		if err != nil || len(reports) == 0 {
			page.Unavailable = append(page.Unavailable, "boot")
		} else {
			for _, report := range reports {
				for _, check := range report.Checks {
					level := "info"
					if check.State != "ok" && check.State != "available" {
						level = "warning"
					}
					rows = append(rows, maintenanceEvent{Time: report.Checked, Source: "boot", Boot: report.BootID,
						Level: level, Message: scrubLog(check.Name + " · " + check.State + " · " + check.Detail)})
				}
			}
		}
	}
	filtered := rows[:0]
	for _, e := range rows {
		if (f.Level == "" || e.Level == f.Level) && (f.Task == "" || e.Task == f.Task) && (f.Boot == "" || strings.ReplaceAll(e.Boot, "-", "") == strings.ReplaceAll(f.Boot, "-", "")) &&
			(f.Start.IsZero() || !e.Time.Before(f.Start)) && (f.End.IsZero() || !e.Time.After(f.End)) {
			filtered = append(filtered, e)
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].Time.After(filtered[j].Time) })
	page.Entries = filtered
	return page, nil
}

func journalEvents(ctx context.Context, filter logFilter) ([]maintenanceEvent, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	args := []string{"--no-pager", "--quiet", "--output=json", "--lines=401",
		"-u", "htool-account.service", "-u", "htool-hardware.service", "-u", "htool-maintenance.service", "-u", "htool-ssd.service",
		"-u", "bluetooth.service", "-u", "udisks2.service", "-u", "htool-wifi.service", "-u", "htool-wifi-failover.service", "-u", "htool-factory-reset.service", "-u", "htool-restore-recovery.service",
		"-u", "ssh.service", "-u", "htool-userdata-identity.service", "-u", "systemd-growfs-root.service", "-u", "docker.service", "-u", "containerd.service", "-u", "1panel*.service"}
	if !filter.Start.IsZero() {
		args = append(args, "--since", filter.Start.Format("2006-01-02 15:04:05 UTC"))
	}
	if !filter.End.IsZero() {
		args = append(args, "--until", filter.End.Format("2006-01-02 15:04:05 UTC"))
	}
	data, err := exec.CommandContext(ctx, "/usr/bin/journalctl", args...).Output()
	if err != nil {
		return nil, err
	}
	var events []maintenanceEvent
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(make([]byte, 4096), 256<<10)
	for s.Scan() {
		var j map[string]any
		if json.Unmarshal(s.Bytes(), &j) != nil {
			continue
		}
		t, _ := j["__REALTIME_TIMESTAMP"].(string)
		micros, _ := strconv.ParseInt(t, 10, 64)
		p, _ := j["PRIORITY"].(string)
		lvl := "info"
		switch p {
		case "0", "1", "2", "3":
			lvl = "error"
		case "4":
			lvl = "warning"
		}
		unit, _ := j["_SYSTEMD_UNIT"].(string)
		boot, _ := j["_BOOT_ID"].(string)
		msg, _ := j["MESSAGE"].(string)
		events = append(events, maintenanceEvent{Time: time.UnixMicro(micros).UTC(), Source: "system", Level: lvl, Boot: boot, Message: scrubLog(unit + " " + msg)})
	}
	if len(events) > 400 {
		if err := s.Err(); err != nil {
			return events[len(events)-400:], errors.Join(errLogWindow, err)
		}
		return events[len(events)-400:], errLogWindow
	}
	return events, s.Err()
}

func aptEvents() ([]maintenanceEvent, error) {
	var rows []maintenanceEvent
	var unavailable error
	limited := false
	for _, filename := range []string{"/var/log/dpkg.log", "/var/log/apt/term.log"} {
		data, err := os.ReadFile(filename)
		if err != nil {
			unavailable = errors.Join(unavailable, err)
			continue
		}
		if len(data) > 256<<10 {
			limited = true
			data = data[len(data)-(256<<10):]
			_, dataAfterFirst, _ := bytes.Cut(data, []byte{'\n'})
			data = dataAfterFirst
		}
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		limited = limited || len(lines) > 200
		for _, line := range lines[max(0, len(lines)-200):] {
			if line == "" {
				continue
			}
			level := "info"
			if strings.HasPrefix(line, "E:") || strings.Contains(strings.ToLower(line), "error") {
				level = "error"
			}
			at := time.Time{}
			if len(line) >= 19 {
				at, _ = time.ParseInLocation("2006-01-02 15:04:05", line[:19], time.Local)
			}
			rows = append(rows, maintenanceEvent{Time: at, Source: "apt", Level: level, Message: scrubLog(filepath.Base(filename) + " " + line)})
		}
	}
	if limited {
		if unavailable == nil {
			return rows, errLogWindow
		}
		unavailable = errors.Join(unavailable, errLogWindow)
	}
	return rows, unavailable
}

func (l *maintenanceLogs) clear(until time.Time, preview bool) (int, int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	path := filepath.Join(l.dir, "managed.jsonl")
	entries := readManaged(path)
	keep := entries[:0]
	count := 0
	var size int64
	for _, event := range entries {
		if !event.Time.After(until) {
			count++
			encoded, _ := json.Marshal(event)
			size += int64(len(encoded) + 1)
		} else {
			keep = append(keep, event)
		}
	}
	if preview || count == 0 {
		return count, size, nil
	}
	return count, size, writeManaged(path, keep, time.Now())
}

func (l *maintenanceLogs) archive(ctx context.Context, f logFilter) (portable.Manifest, []backupSource, error) {
	var sources []backupSource
	requested := []string{f.Source}
	if f.Source == "" {
		requested = []string{"managed", "audit", "system", "apt", "boot"}
	}
	for _, source := range requested {
		f.Source = source
		page, err := l.logRows(ctx, f)
		if err != nil {
			return portable.Manifest{}, nil, err
		}
		const limit = 1500
		truncated := len(page.Limited) > 0 || len(page.Entries) > limit
		rows := page.Entries[:min(len(page.Entries), limit)]
		unavailable := len(page.Unavailable) > 0
		b, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			return portable.Manifest{}, nil, err
		}
		item := payloadSource("log", source, b)
		if unavailable && len(rows) == 0 {
			item.Status, item.Note = "unavailable", "来源缺失或不可读"
		} else {
			var notes []string
			if unavailable {
				notes = append(notes, "部分来源不可读")
			}
			if truncated {
				notes = append(notes, "已达到日志读取或导出上限")
			}
			item.Note = strings.Join(notes, "。")
			item.warn = item.Note
		}
		sources = append(sources, item)
	}
	m := portable.Manifest{Version: portable.Version, Created: time.Now().UTC(), Kind: "logs", Sensitive: true}
	for _, s := range sources {
		m.Items = append(m.Items, s.Item)
	}
	return m, sources, nil
}

func logRestoreResult(paths map[string]string) string {
	return fmt.Sprintf("还原完成，%d 项包含旧副本或恢复文件路径", len(paths))
}
