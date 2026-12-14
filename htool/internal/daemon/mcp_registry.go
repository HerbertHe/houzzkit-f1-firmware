package daemon

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
)

const (
	mcpSkillPath = "skills/houzzkit-maintenance/SKILL.md"
	mcpSkillURI  = "houzzkit://maintenance/skill"
	mcpAccount   = "htool-mcp"
	mcpURL       = "/api/v1/mcp"
	mcpPage      = "/maintenance/mcp"
	mcpSocket    = "/run/htool-mcp.sock"
)

type mcpTool struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Approval    bool   `json:"approval"`
}

var mcpTools = []mcpTool{
	{"device_health", "设备健康", "Read firmware release, uptime and available root filesystem space.", false},
	{"service_status", "服务状态", "Read the fixed workbench, SSH and container service and socket states.", false},
	{"start_workbench", "启动工作台", "Start htoold.service without restarting an active service.", false},
	{"retry_ssd_mount", "重试 SSD 挂载", "Mount the already configured SSD. This may resume containers. Requires web approval.", true},
}

type mcpKey struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	PublicKey   string    `json:"public_key,omitempty"`
	Fingerprint string    `json:"fingerprint"`
	State       string    `json:"state"`
	Expires     time.Time `json:"expires"`
	Tools       []string  `json:"tools"`
}

func (k mcpKey) active(now time.Time) bool { return k.State == "enabled" && now.Before(k.Expires) }

type mcpApproval struct {
	ID          string    `json:"id"`
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	Tool        string    `json:"tool"`
	Target      string    `json:"target"`
	UUID        string    `json:"uuid"`
	Expires     time.Time `json:"expires"`
	State       string    `json:"state"`
}

type mcpEvent struct {
	At          time.Time `json:"at"`
	Actor       string    `json:"actor"`
	Target      string    `json:"target"`
	Action      string    `json:"action"`
	State       string    `json:"state"`
	Client      string    `json:"client_id,omitempty"`
	ClientName  string    `json:"client_name,omitempty"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	Tools       *[]string `json:"tools,omitempty"`
	Request     string    `json:"request_id,omitempty"`
	Approval    string    `json:"approval_id,omitempty"`
	SSD         string    `json:"ssd_uuid,omitempty"`
	Cleared     int       `json:"cleared_count,omitempty"`
}

type mcpRegistry struct {
	Keys      map[string]mcpKey      `json:"keys"`
	Approvals map[string]mcpApproval `json:"approvals"`
	Audit     []mcpEvent             `json:"audit"`
	dirty     bool
}

type mcpChange struct {
	Action    string   `json:"action"`
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	PublicKey string   `json:"public_key"`
	Days      int      `json:"days"`
	Tools     []string `json:"tools"`
}

func mcpStatePath() string {
	if usesUserdataProfile() {
		return filepath.Join(sharedIdentityRoot, "mcp.json")
	}
	return "/etc/htool/mcp.json"
}

func readMCPRegistry(path string) (mcpRegistry, error) {
	state := mcpRegistry{Keys: map[string]mcpKey{}, Approvals: map[string]mcpApproval{}, Audit: []mcpEvent{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, err
	}
	if state.Keys == nil || state.Approvals == nil {
		return state, errors.New("MCP 授权记录无效")
	}
	return state, nil
}

func changeMCPRegistry(path string, edit func(*mcpRegistry) error) error {
	file, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	state, err := readMCPRegistry(path)
	if err != nil {
		return err
	}
	if err := edit(&state); err != nil {
		return err
	}
	if !state.dirty {
		return nil
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return atomicWrite(path, raw)
}

func (s *mcpRegistry) audit(event mcpEvent, now time.Time) {
	// Coalesce a revoked session's repeated denials instead of evicting
	// recent approvals and writing the registry for every rejected call.
	if event.Action == "invoke" && event.State == "denied" {
		for i := len(s.Audit) - 1; i >= 0; i-- {
			previous := s.Audit[i]
			elapsed := now.Sub(previous.At)
			if elapsed >= time.Minute || (previous.Client == event.Client && previous.Action != "invoke") {
				break
			}
			if elapsed >= 0 && previous.Actor == event.Actor && previous.Target == event.Target && previous.Action == event.Action &&
				previous.State == event.State && previous.Approval == event.Approval {
				return
			}
		}
	}
	event.At = now
	if key, exists := s.Keys[event.Client]; exists {
		event.ClientName, event.Fingerprint = key.Name, key.Fingerprint
	}
	s.Audit = append(s.Audit, event)
	s.dirty = true
	if len(s.Audit) > 512 {
		s.Audit = s.Audit[len(s.Audit)-512:]
	}
}

func (s *mcpRegistry) expire(now time.Time) {
	for id, approval := range s.Approvals {
		if !now.Before(approval.Expires) || !s.Keys[approval.Key].active(now) {
			delete(s.Approvals, id)
		}
	}
}

func mcpKeyID(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == 32 && strings.ToLower(value) == value && err == nil
}

func parseMCPPublicKey(value string) (string, string, error) {
	value = strings.TrimSpace(value)
	if len(value) > 1024 || strings.ContainsAny(value, "\r\n") {
		return "", "", errors.New("请输入一行 OpenSSH Ed25519 公钥")
	}
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(value))
	if err != nil || key.Type() != ssh.KeyAlgoED25519 || len(options) != 0 || len(strings.TrimSpace(string(rest))) != 0 {
		return "", "", errors.New("请输入一行不带选项的 OpenSSH Ed25519 公钥")
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), ssh.FingerprintSHA256(key), nil
}

func normalizeMCPGrants(grants []string) ([]string, error) {
	allowed := []string{}
	for _, tool := range mcpTools {
		if slices.Contains(grants, tool.ID) {
			allowed = append(allowed, tool.ID)
		}
	}
	if len(allowed) != len(grants) {
		return nil, errors.New("授权包含未知或重复的工具")
	}
	return allowed, nil
}

func (s *mcpRegistry) edit(change mcpChange, actor string, now time.Time, target mcpSSDTarget) error {
	if change.Action == "clear-audit" {
		count := len(s.Audit)
		if count > 0 && (count != 1 || s.Audit[0].Action != "clear-audit") {
			s.Audit = nil
			s.audit(mcpEvent{Actor: actor, Action: change.Action, State: "success", Cleared: count}, now)
		}
		return nil
	}
	s.expire(now)
	if change.Action == "approve" || change.Action == "deny" {
		item, ok := s.Approvals[change.ID]
		if !ok || item.State != "pending" {
			return errors.New("确认请求已失效或处理")
		}
		if change.Action == "approve" && (target.revision == "" || item.Target != target.revision) {
			return errors.New("SSD 绑定已变化，请客户端重新申请确认")
		}
		item.State = "approved"
		if change.Action == "deny" {
			item.State = "denied"
		}
		s.Approvals[item.ID] = item
		s.audit(mcpEvent{Actor: actor, Target: item.Tool, Client: item.Key, Action: change.Action, State: item.State, Approval: item.ID, SSD: item.UUID}, now)
		return nil
	}

	key, exists := s.Keys[change.ID]
	if change.Action == "forget" && exists && (key.State == "revoked" || !now.Before(key.Expires)) {
		s.audit(mcpEvent{Actor: actor, Target: key.ID, Client: key.ID, Action: change.Action, State: "removed"}, now)
		delete(s.Keys, key.ID)
		return nil
	}
	if change.Action != "create" && (!exists || key.State == "revoked") {
		return errors.New("客户端不存在或已撤销")
	}
	switch change.Action {
	case "create", "rotate":
		public, fingerprint, err := parseMCPPublicKey(change.PublicKey)
		if err != nil {
			return err
		}
		for _, existing := range s.Keys {
			if existing.Fingerprint == fingerprint {
				return errors.New("该公钥已有记录，请使用新的公钥")
			}
		}
		if len(s.Keys) >= 128 {
			return errors.New("客户端记录已达上限，请删除已撤销的记录")
		}
		id, err := randomID()
		if err != nil {
			return err
		}
		if change.Action == "create" {
			name := strings.TrimSpace(change.Name)
			if name == "" || len([]rune(name)) > 48 || strings.ContainsFunc(name, unicode.IsControl) || change.Days < 1 || change.Days > 365 {
				return errors.New("请输入 1–48 个字符的名称和 1–365 天有效期")
			}
			key = mcpKey{Name: name, State: "enabled", Expires: now.AddDate(0, 0, change.Days), Tools: []string{}}
		} else {
			if !now.Before(key.Expires) {
				return errors.New("已过期，请创建新的客户端")
			}
			previous := key
			previous.State = "revoked"
			s.Keys[previous.ID] = previous
			s.audit(mcpEvent{Actor: actor, Target: previous.ID, Client: previous.ID, Action: "rotate-old-key", State: "revoked"}, now)
		}
		key.ID, key.PublicKey, key.Fingerprint = id, public, fingerprint
	case "grant":
		tools, err := normalizeMCPGrants(change.Tools)
		if err != nil {
			return err
		}
		key.Tools = tools
	case "pause":
		key.State = "paused"
	case "enable":
		if !now.Before(key.Expires) {
			return errors.New("已过期，请创建新的客户端")
		}
		key.State = "enabled"
	case "revoke":
		key.State = "revoked"
	default:
		return errors.New("不支持的 MCP 管理操作")
	}
	s.Keys[key.ID] = key
	for id, item := range s.Approvals {
		current := s.Keys[item.Key]
		if !current.active(now) || !slices.Contains(current.Tools, item.Tool) {
			delete(s.Approvals, id)
		}
	}
	event := mcpEvent{Actor: actor, Target: key.ID, Client: key.ID, Action: change.Action, State: key.State}
	if change.Action == "grant" {
		event.Tools = &key.Tools
	}
	s.audit(event, now)
	return nil
}

func mcpAuthorizedKeys(account string) error {
	if account != mcpAccount || os.Geteuid() != 0 || resetPending(filepath.Join(maintenanceDir, resetFile)) {
		return errors.New("invalid MCP authorized-keys caller")
	}
	state, err := readMCPRegistry(mcpStatePath())
	if err != nil {
		return err
	}
	for id, key := range state.Keys {
		if !mcpKeyID(id) || !key.active(time.Now()) {
			continue
		}
		public, fingerprint, err := parseMCPPublicKey(key.PublicKey)
		if err != nil || fingerprint != key.Fingerprint {
			continue
		}
		fmt.Printf("restrict,command=\"/usr/local/bin/htoold mcp %s\" %s\n", id, public)
	}
	return nil
}
