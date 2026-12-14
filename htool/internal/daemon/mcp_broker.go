package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/web"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpOperationTimeout = 25 * time.Second

type mcpCall struct {
	Tool      string `json:"tool"`
	Approval  string `json:"approval,omitempty"`
	requestID string
}

type mcpResponse struct {
	Tools []mcpTool      `json:"tools,omitempty"`
	Data  map[string]any `json:"data,omitempty"`
	Error string         `json:"error,omitempty"`
}

type mcpPeer struct{}

type mcpSSDTarget struct {
	id       string
	uuid     string
	revision string
}

func currentMCPSSDTarget() mcpSSDTarget {
	return readMCPSSDTarget(ssdBindingPath())
}

func readMCPSSDTarget(path string) mcpSSDTarget {
	file, err := os.Open(path)
	if err != nil {
		return mcpSSDTarget{}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return mcpSSDTarget{}
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	raw, err := io.ReadAll(io.LimitReader(file, 4097))
	if !ok || err != nil || len(raw) > 4096 {
		return mcpSSDTarget{}
	}
	binding, err := decodeSSDBinding(raw)
	if err != nil || binding.Pending {
		return mcpSSDTarget{}
	}
	id := ssdBindingID(binding)
	// SSD binding writes replace the file atomically. Include the opened
	// inode so approving an old record cannot approve a newly bound disk.
	record := fmt.Sprintf("%s:%d:%d:%d", id, stat.Dev, stat.Ino, info.ModTime().UnixNano())
	return mcpSSDTarget{id: id, uuid: binding.UUID, revision: fmt.Sprintf("%x", sha256.Sum256([]byte(record)))}
}

func pendingMCPMaintenance(dir string) bool {
	return resetPending("/userdata/.houzzkit-ota-control/task.json") ||
		resetPending(filepath.Join(dir, "restore-transaction.json"))
}

func runMCPBroker(listener net.Listener) error {
	account, err := user.Lookup(mcpAccount)
	if err != nil {
		return err
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || uid == 0 {
		return errors.New("invalid MCP service UID")
	}
	server := &http.Server{
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 32 * time.Second,
		IdleTimeout: 10 * time.Second, MaxHeaderBytes: 4096,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, mcpPeer{}, isPeer(conn, uint32(uid)))
		},
		Handler: http.HandlerFunc(serveMCPBroker),
	}
	return server.Serve(listener)
}

func serveMCPBroker(w http.ResponseWriter, r *http.Request) {
	ok, _ := r.Context().Value(mcpPeer{}).(bool)
	id := r.Header.Get("X-Htool-Mcp-Key")
	if !ok || !mcpKeyID(id) || resetPending(filepath.Join(maintenanceDir, resetFile)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost || (r.URL.Path != "/tools" && r.URL.Path != "/call") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	var reply mcpResponse
	if r.URL.Path == "/tools" {
		state, err := readMCPRegistry(mcpStatePath())
		if err != nil || !state.Keys[id].active(time.Now()) {
			reply.Error = "MCP 客户端授权无效"
		} else {
			for _, tool := range mcpTools {
				if slices.Contains(state.Keys[id].Tools, tool.ID) {
					reply.Tools = append(reply.Tools, tool)
				}
			}
		}
	} else {
		var call mcpCall
		if err := decodeJSON(http.MaxBytesReader(w, r.Body, 4096), &call); err != nil {
			reply.Error = "请求参数无效"
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), mcpOperationTimeout)
			defer cancel()
			data, err := executeMCP(ctx, id, call)
			reply.Data = data
			if err != nil {
				reply.Error = err.Error()
			}
		}
	}
	_ = json.NewEncoder(w).Encode(reply)
}

// authorizeMCPCall commits the start event and any approval consumption in the same transaction.
func authorizeMCPCall(s *mcpRegistry, id string, call mcpCall, target mcpSSDTarget, now time.Time) (map[string]any, error) {
	s.expire(now)
	key := s.Keys[id]
	if !key.active(now) || !slices.Contains(key.Tools, call.Tool) {
		s.audit(mcpInvocationEvent(id, call, "denied", mcpSSDTarget{}), now)
		return nil, errors.New("工具未授权或客户端已失效")
	}
	var intent map[string]any
	if call.Tool == "retry_ssd_mount" {
		if target.revision == "" {
			s.audit(mcpInvocationEvent(id, call, "unavailable", target), now)
			return nil, errors.New("没有可重试挂载的 SSD，或设备正在执行其他维护操作")
		}
		if call.Approval != "" {
			item := s.Approvals[call.Approval]
			if item.Key != id || item.Tool != call.Tool || item.Target != target.revision || item.State != "approved" {
				s.audit(mcpInvocationEvent(id, call, "denied", mcpSSDTarget{}), now)
				return nil, errors.New("需要有效的工作台确认，或 SSD 绑定已变化")
			}
			delete(s.Approvals, item.ID)
		} else {
			for _, item := range s.Approvals {
				if item.Key == id && item.Target == target.revision && item.Tool == call.Tool {
					if item.State == "denied" {
						return nil, errors.New("工作台已拒绝请求")
					}
					return mcpApprovalReply(item), nil
				}
			}
			if len(s.Approvals) >= 64 {
				return nil, errors.New("待处理确认数量已达上限")
			}
			approvalID, err := randomID()
			if err != nil {
				return nil, err
			}
			item := mcpApproval{ID: approvalID, Key: id, Name: key.Name, Fingerprint: key.Fingerprint, Tool: call.Tool, Target: target.revision, UUID: target.uuid, State: "pending", Expires: now.Add(5 * time.Minute)}
			s.Approvals[item.ID] = item
			s.audit(mcpEvent{Actor: id, Target: call.Tool, Action: "request", State: "pending", Client: id, Approval: item.ID, SSD: item.UUID}, now)
			intent = mcpApprovalReply(item)
		}
	}
	if intent == nil {
		s.audit(mcpInvocationEvent(id, call, "started", target), now)
	}
	return intent, nil
}

func mcpInvocationEvent(id string, call mcpCall, state string, target mcpSSDTarget) mcpEvent {
	event := mcpEvent{Actor: id, Target: call.Tool, Client: id, State: state, Action: "invoke", Request: call.requestID, SSD: target.uuid}
	if mcpKeyID(call.Approval) && state != "denied" {
		event.Approval = call.Approval
	}
	return event
}

func mcpApprovalReply(item mcpApproval) map[string]any {
	status, message := "approval_required", "请在工作台的 MCP 维护 → 待确认中确认，然后使用同一客户端和 approval_id 重试。"
	if item.State == "approved" {
		status, message = "approved", "工作台已确认，请使用同一客户端提交 approval_id 执行。"
	}
	return map[string]any{"status": status, "approval_id": item.ID, "expires": item.Expires, "message": message}
}

func executeMCP(ctx context.Context, id string, call mcpCall) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(mcpTools, func(tool mcpTool) bool { return tool.ID == call.Tool }) {
		return nil, errors.New("未知工具")
	}
	var err error
	call.requestID, err = randomID()
	if err != nil {
		return nil, err
	}
	var target mcpSSDTarget
	var unlock func()
	var prepErr error
	writes := call.Tool == "retry_ssd_mount" || call.Tool == "start_workbench"
	if writes {
		m := maintenance{dir: maintenanceDir}
		unlock, prepErr = m.lockData()
		if unlock != nil {
			defer unlock()
		}
		if prepErr == nil && pendingMCPMaintenance(m.dir) {
			prepErr = errMaintenanceBusy
		}
		if prepErr == nil && call.Tool == "retry_ssd_mount" {
			target = currentMCPSSDTarget()
		}
	}
	path := mcpStatePath()
	var decision error
	var data map[string]any
	var started mcpEvent
	err = changeMCPRegistry(path, func(s *mcpRegistry) error {
		if decision = ctx.Err(); decision != nil {
			return nil
		}
		data, decision = authorizeMCPCall(s, id, call, target, time.Now().UTC())
		if decision == nil && data == nil {
			started = s.Audit[len(s.Audit)-1]
		}
		return nil // Persist denials as well as accepted operations.
	})
	if err != nil {
		return nil, errors.New("无法记录 MCP 操作")
	}
	if decision != nil || data != nil {
		return data, decision
	}
	if prepErr == nil {
		if writes {
			// Authorization, audit start, and single-use approval consumption
			// have committed. Finish the accepted action even if SSH closes.
			var cancel context.CancelFunc
			ctx, cancel = acceptedMCPWriteContext(ctx)
			defer cancel()
		}
		if prepErr = ctx.Err(); prepErr == nil {
			data, prepErr = runMCPTool(ctx, call.Tool, target.id)
		}
	}
	outcome := "success"
	if prepErr != nil {
		outcome = "failed"
	}
	if err := changeMCPRegistry(path, func(s *mcpRegistry) error {
		started.State = outcome
		s.audit(started, time.Now().UTC())
		return nil
	}); err != nil {
		return nil, errors.New("操作结果未能写入审计，请在工作台核对状态")
	}
	if errors.Is(prepErr, errMaintenanceBusy) {
		return nil, prepErr
	}
	if prepErr != nil {
		return nil, errors.New("操作失败，请在工作台检查对应的服务或设备状态")
	}
	return data, nil
}

func acceptedMCPWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(context.WithoutCancel(ctx), deadline)
	}
	return context.WithTimeout(context.WithoutCancel(ctx), mcpOperationTimeout)
}

func runMCPTool(ctx context.Context, tool, target string) (map[string]any, error) {
	switch tool {
	case "device_health":
		var fs syscall.Statfs_t
		if err := syscall.Statfs("/", &fs); err != nil {
			return nil, err
		}
		uptime, err := os.ReadFile("/proc/uptime")
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(string(uptime))
		if len(fields) == 0 {
			return nil, errors.New("unavailable uptime")
		}
		seconds, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			return nil, err
		}
		return map[string]any{"firmware": readFirmwareMetadata(), "uptime_seconds": seconds,
			"root_available_bytes": uint64(fs.Bavail) * uint64(fs.Bsize)}, nil
	case "service_status":
		return mcpServiceStatus(ctx)
	case "start_workbench":
		err := exec.CommandContext(ctx, "/usr/bin/systemctl", "start", "--no-block", "htoold.service").Run()
		return map[string]any{"status": "start_requested"}, err
	case "retry_ssd_mount":
		err := applySSDAction(ctx, "retry", target)
		return map[string]any{"status": "mounted"}, err
	default:
		return nil, errors.New("unknown tool")
	}
}

func mcpServiceStatus(ctx context.Context) (map[string]any, error) {
	result := map[string]any{}
	known := 0
	for _, unit := range []string{"htoold.service", "htool-web.socket", "ssh.service", "ssh.socket",
		"docker.service", "docker.socket", "containerd.service"} {
		output, _ := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--property=LoadState", "--property=ActiveState", unit).Output()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		state := mcpSystemdState(string(output))
		if state != "unknown" {
			known++
		}
		result[unit] = state
	}
	if known == 0 {
		return nil, errors.New("无法读取本机 systemd 单元状态")
	}
	return result, nil
}

func mcpSystemdState(output string) string {
	state := "unknown"
	for _, line := range strings.Split(output, "\n") {
		if line == "LoadState=not-found" {
			return "not-found"
		}
		if value, ok := strings.CutPrefix(line, "ActiveState="); ok && value != "" {
			state = value
		}
	}
	return state
}

func callMCPBroker(ctx context.Context, client *http.Client, id, endpoint string, call mcpCall) (mcpResponse, error) {
	var reply mcpResponse
	raw, err := json.Marshal(call)
	if err != nil {
		return reply, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://localhost"+endpoint, bytes.NewReader(raw))
	if err != nil {
		return reply, err
	}
	req.Header.Set("X-Htool-Mcp-Key", id)
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		return reply, errors.New("MCP 本地维护服务不可用")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return reply, errors.New("MCP 本地维护请求被拒绝")
	}
	err = json.NewDecoder(io.LimitReader(response.Body, 128*1024)).Decode(&reply)
	if reply.Error != "" {
		err = errors.New(reply.Error)
	}
	return reply, err
}

func runMCPStdio(ctx context.Context, id string) error {
	if !mcpKeyID(id) {
		return errors.New("invalid MCP client ID")
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", mcpSocket)
		},
	}}
	defer client.CloseIdleConnections()
	loadTools := func(ctx context.Context) ([]mcpTool, error) {
		catalog, err := callMCPBroker(ctx, client, id, "/tools", mcpCall{})
		return catalog.Tools, err
	}
	if _, err := loadTools(ctx); err != nil {
		return err
	}
	return serveMCPStdio(ctx, makeMCPServer(func(ctx context.Context, call mcpCall) (mcpResponse, error) {
		return callMCPBroker(ctx, client, id, "/call", call)
	}, loadTools))
}

func makeMCPServer(invoke func(context.Context, mcpCall) (mcpResponse, error), loadTools func(context.Context) ([]mcpTool, error)) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "houzzkit-force1", Version: "1.0.0"}, &mcp.ServerOptions{
		PageSize:     len(mcpTools),
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			switch method {
			case "tools/list":
				allowed, err := loadTools(ctx)
				if err != nil {
					return nil, err
				}
				result, err := next(ctx, method, request)
				if err != nil {
					return nil, err
				}
				catalog := result.(*mcp.ListToolsResult)
				catalog.Tools = slices.DeleteFunc(catalog.Tools, func(tool *mcp.Tool) bool {
					return !slices.ContainsFunc(allowed, func(item mcpTool) bool { return item.ID == tool.Name })
				})
				return catalog, nil
			case "resources/list", "resources/read":
				if _, err := loadTools(ctx); err != nil {
					return nil, err
				}
			}
			return next(ctx, method, request)
		}
	})
	server.AddResource(&mcp.Resource{
		URI: mcpSkillURI, Name: "houzzkit-maintenance", Title: "Houzzkit 维护技能",
		Description: "SKILL.md for authorized maintenance of this Force1 device.", MIMEType: "text/markdown",
	}, func(ctx context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		raw, err := web.Files.ReadFile(mcpSkillPath)
		if err != nil {
			return nil, err
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{
			{URI: mcpSkillURI, MIMEType: "text/markdown", Text: string(raw)},
		}}, nil
	})
	for _, tool := range mcpTools {
		name := tool.ID
		annotations := &mcp.ToolAnnotations{ReadOnlyHint: name == "device_health" || name == "service_status"}
		if name == "start_workbench" {
			destructive := false
			annotations.DestructiveHint = &destructive
			annotations.IdempotentHint = true
		}
		definition := &mcp.Tool{Name: name, Description: tool.Description, Annotations: annotations}
		if tool.Approval {
			type approvalInput struct {
				ApprovalID string `json:"approval_id,omitempty" jsonschema:"One-time approval ID returned by an earlier call"`
			}
			mcp.AddTool(server, definition, func(ctx context.Context, _ *mcp.CallToolRequest, args approvalInput) (*mcp.CallToolResult, map[string]any, error) {
				reply, err := invoke(ctx, mcpCall{Tool: name, Approval: args.ApprovalID})
				return nil, reply.Data, err
			})
		} else {
			mcp.AddTool(server, definition, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string]any, error) {
				reply, err := invoke(ctx, mcpCall{Tool: name})
				return nil, reply.Data, err
			})
		}
	}
	return server
}

func serveMCPStdio(ctx context.Context, server *mcp.Server) error {
	if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil {
		return fmt.Errorf("MCP stdio: %w", err)
	}
	return nil
}
