package daemon

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/web"
	"golang.org/x/crypto/ssh"
)

func mcpHostFingerprint() string {
	dir := "/etc/ssh"
	if usesUserdataProfile() {
		dir = filepath.Join(sharedIdentityRoot, "ssh/etc/ssh")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "ssh_host_ed25519_key.pub"))
	if err != nil {
		return ""
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(raw)
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(key)
}

func (m *maintenance) handleMCP(w http.ResponseWriter, r *http.Request, owner string) {
	if r.URL.Path == mcpURL+"/operate" {
		var input mcpChange
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if !readJSON(w, r, &input) {
			return
		}
		if err := m.applyMCPChange(mcpStatePath(), input, "管理员会话 "+owner[:12]); err != nil {
			maintenanceError(w, err)
			return
		}
		writeResult(w, result{State: "saved"})
		return
	}

	state, err := readMCPRegistry(mcpStatePath())
	if err != nil {
		maintenanceError(w, err)
		return
	}
	now := time.Now().UTC()
	state.expire(now)
	target := currentMCPSSDTarget()
	keys := make([]mcpKey, 0, len(state.Keys))
	for _, key := range state.Keys {
		key.PublicKey = ""
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b mcpKey) int {
		if value := strings.Compare(a.Name, b.Name); value != 0 {
			return value
		}
		return strings.Compare(a.ID, b.ID)
	})
	approvals := make([]mcpApproval, 0, len(state.Approvals))
	for _, item := range state.Approvals {
		if item.State == "pending" && item.Target == target.revision {
			approvals = append(approvals, item)
		}
	}
	slices.SortFunc(approvals, func(a, b mcpApproval) int { return a.Expires.Compare(b.Expires) })
	slices.Reverse(state.Audit)
	maintenanceJSON(w, map[string]any{
		"clients": keys, "tools": mcpTools, "approvals": approvals, "audit": state.Audit,
		"host_fingerprint": mcpHostFingerprint(), "server_time": now,
	})
}

// Disabling a credential, denying approval or clearing audit needs only the MCP registry lock.
func (m *maintenance) applyMCPChange(path string, input mcpChange, actor string) error {
	var target mcpSSDTarget
	switch input.Action {
	case "pause", "revoke", "deny", "clear-audit":
	default:
		unlock, err := m.lockData()
		if err != nil {
			return err
		}
		defer unlock()
		if pendingMCPMaintenance(m.dir) {
			return errMaintenanceBusy
		}
		if input.Action == "approve" {
			target = currentMCPSSDTarget()
		}
	}
	return changeMCPRegistry(path, func(s *mcpRegistry) error {
		if resetPending(filepath.Join(m.dir, resetFile)) {
			return errors.New("正在恢复出厂，请等待重启完成")
		}
		return s.edit(input, actor, time.Now().UTC(), target)
	})
}

func (h webHandler) serveMCPSkill(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	if !h.sessions.valid(r) {
		writeResult(w, result{Code: 401, Error: "请以系统管理员身份登录。"})
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="SKILL.md"`)
	http.ServeFileFS(w, r, web.Files, mcpSkillPath)
}
