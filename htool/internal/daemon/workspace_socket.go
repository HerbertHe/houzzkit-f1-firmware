package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func sameWebSocketOrigin(r *http.Request, host string) bool {
	origin, https := strings.CutPrefix(r.Header.Get("Origin"), "https://")
	return https && requestHost(r, origin) == host
}

type workspaceEvent struct {
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

func (h webHandler) workspaceSocket(w http.ResponseWriter, r *http.Request, host string) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	if !h.sessions.valid(r) {
		writeResult(w, result{Code: 401, Error: "请以系统管理员身份登录。"})
		return
	}
	if !sameWebSocketOrigin(r, host) {
		writeResult(w, result{Code: 403, Error: "无法确认请求来源。"})
		return
	}
	topic := r.URL.Query().Get("topic")
	switch topic {
	case "hardware", "tasks", "containers", "network", "removable", "ssd":
	default:
		writeResult(w, result{Code: 400, Error: "未知的工作台数据类型。"})
		return
	}
	upgrader := websocket.Upgrader{HandshakeTimeout: 3 * time.Second,
		CheckOrigin: func(r *http.Request) bool { return sameWebSocketOrigin(r, host) }}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	conn.SetReadLimit(32)
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(20 * time.Second)) })
	go func() {
		// The stream accepts control frames only.
		_, _, _ = conn.ReadMessage()
		cancel()
	}()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	ping := time.NewTicker(5 * time.Second)
	defer ping.Stop()
	var last []byte
	publish := func() bool {
		if ctx.Err() != nil {
			return false
		}
		data, sampleErr := workspaceSnapshot(ctx, topic, sessionToken(r))
		event := workspaceEvent{Data: data}
		if sampleErr != nil {
			event.Error = sampleErr.Error()
		}
		if !h.sessions.valid(r) {
			_ = conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(4001, "session expired"), time.Now().Add(2*time.Second))
			return false
		}
		payload, err := json.Marshal(event)
		if err != nil {
			return false
		}
		if bytes.Equal(last, payload) {
			return true
		}
		_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
		if conn.WriteMessage(websocket.TextMessage, payload) != nil {
			return false
		}
		last = payload
		return true
	}
	var storageEvents <-chan struct{}
	if topic == "ssd" {
		storageEvents = ssdDeviceEvents(ctx)
	}
	if !publish() {
		return
	}
	lastSample := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-storageEvents:
			if time.Since(lastSample) >= 500*time.Millisecond {
				lastSample = time.Now()
				if !publish() {
					return
				}
			}
		case <-tick.C:
			lastSample = time.Now()
			if !publish() {
				return
			}
		case <-ping.C:
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(2*time.Second)) != nil {
				return
			}
		}
	}
}

func workspaceSnapshot(ctx context.Context, topic, session string) (json.RawMessage, error) {
	if topic == "hardware" {
		reply := requestHardware(hardwareRequest{Operation: "live"})
		if reply.Live == nil {
			return nil, errors.New("实时硬件数据暂时不可用。")
		}
		return json.Marshal(reply.Live)
	}
	path, message := "/api/v1/storage/tasks", "维护任务暂时无法读取。"
	if topic == "containers" {
		path, message = "/api/v1/containers", "Docker 容器状态暂时无法读取。"
	}
	if topic == "network" {
		path, message = "/api/v1/network", "网络状态暂时无法读取。"
	}
	if topic == "removable" {
		path, message = "/api/v1/storage/removable", "可移动存储暂时无法读取。"
	}
	if topic == "ssd" {
		path, message = ssdInventoryURL, "SSD 状态暂时无法读取。"
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+path, nil)
	if err != nil {
		return nil, errors.New(message)
	}
	r.Header.Set("X-Htool-Owner", fmt.Sprintf("%x", sha256.Sum256([]byte(session))))
	response, err := maintenanceProxy.Transport.RoundTrip(r)
	if err != nil {
		return nil, errors.New(message)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New(message)
	}
	const maxSnapshot = 1 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, maxSnapshot+1))
	if err != nil || len(data) > maxSnapshot || !json.Valid(data) {
		return nil, errors.New(message)
	}
	return data, nil
}
