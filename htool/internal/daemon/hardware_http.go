package daemon

import (
	"encoding/json"
	"net"
	"net/http"
	"time"
)

func requestHardware(request hardwareRequest) hardwareReply {
	raw, err := net.DialTimeout("unix", hardwareSocket, 2*time.Second)
	if err != nil {
		return hardwareError(503, "硬件管理服务暂时不可用。")
	}
	conn := raw.(*net.UnixConn)
	defer conn.Close()
	timeout := 9 * time.Second
	if request.Operation == "serial-close" {
		timeout = serialCloseRPCTimeout + time.Second
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if json.NewEncoder(conn).Encode(request) != nil || conn.CloseWrite() != nil {
		return hardwareError(503, "无法连接硬件管理服务。")
	}
	var envelope hardwareEnvelope
	if decodeLimitedJSON(conn, &envelope, 256<<10) != nil {
		return hardwareError(503, "硬件管理服务未返回有效结果。")
	}
	envelope.Reply.Code = envelope.Code
	return envelope.Reply
}

func (h webHandler) hardware(w http.ResponseWriter, r *http.Request, operation string) {
	if !h.sessions.valid(r) {
		writeResult(w, result{Code: 401, Error: "请以系统管理员身份登录。"})
		return
	}
	status := h.request(nil)
	if status.Code != 0 || status.State != "complete" {
		writeResult(w, unavailable())
		return
	}
	reply := requestHardware(hardwareRequest{Operation: operation})
	w.Header().Set("Content-Type", "application/json")
	if reply.Code != 0 {
		w.WriteHeader(reply.Code)
	}
	_ = json.NewEncoder(w).Encode(reply)
}
