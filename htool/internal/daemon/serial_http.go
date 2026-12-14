package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
)

type serialSocketInput struct {
	kind int
	data []byte
}

type serialSocketMessage struct {
	Type string `json:"type"`
	*serialReply
	Error string `json:"error,omitempty"`
}

func (h webHandler) serialHTTP(w http.ResponseWriter, r *http.Request, host string) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	if !h.sessions.valid(r) {
		writeResult(w, result{Code: http.StatusUnauthorized, Error: "请以系统管理员身份登录。"})
		return
	}
	token := sha256.Sum256([]byte(sessionToken(r)))
	request := serialRequest{Owner: hex.EncodeToString(token[:])}
	if r.URL.Path == "/api/v1/serial/ports" {
		reply := requestHardware(hardwareRequest{Operation: "serial-ports", Serial: &request})
		if reply.Code != 0 {
			writeResult(w, result{Code: reply.Code, Error: reply.Error})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			*serialReply
			Config assistantConfig `json:"config"`
		}{reply.Serial, serialConfig})
		return
	}

	sameOrigin := func(r *http.Request) bool {
		return sameWebSocketOrigin(r, host)
	}
	if !sameOrigin(r) {
		writeResult(w, result{Code: http.StatusForbidden, Error: "无法确认请求来源。"})
		return
	}
	query := r.URL.Query()
	request.Port = query.Get("port")
	baud, _ := strconv.Atoi(query.Get("baud"))
	dataBits, _ := strconv.Atoi(query.Get("dataBits"))
	stopBits, _ := strconv.Atoi(query.Get("stopBits"))
	request.Settings = &serialSettings{Baud: baud, DataBits: dataBits, StopBits: stopBits, Parity: query.Get("parity")}
	if status := h.request(nil); status.Code != 0 || status.State != "complete" {
		writeResult(w, unavailable())
		return
	}
	upgrader := websocket.Upgrader{
		HandshakeTimeout: 3 * time.Second,
		CheckOrigin:      sameOrigin,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	h.serveSerialSocket(conn, r, request)
}

func (h webHandler) serveSerialSocket(conn *websocket.Conn, r *http.Request, request serialRequest) {
	defer func() {
		// Shut the network side first when the peer disappears. Drain the UART independently.
		_ = conn.Close()
		if request.Session != "" {
			requestHardware(hardwareRequest{Operation: "serial-close", Serial: &request})
		}
	}()
	write := func(msg serialSocketMessage) error {
		_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
		return conn.WriteJSON(msg)
	}
	reply := requestHardware(hardwareRequest{Operation: "serial-open", Serial: &request})
	if reply.Code != 0 {
		_ = write(serialSocketMessage{Type: "closed", Error: reply.Error})
		return
	}
	request.Session, request.Settings = reply.Serial.Session, nil
	call := func(operation string) hardwareReply {
		return requestHardware(hardwareRequest{Operation: operation, Serial: &request})
	}
	if write(serialSocketMessage{Type: "ready"}) != nil {
		return
	}

	const pongWait = 20 * time.Second
	conn.SetReadLimit(serialPayloadLimit)
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(pongWait)) })
	input := make(chan serialSocketInput)
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer close(input)
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			select {
			case input <- serialSocketInput{kind, data}:
			case <-done:
				return
			}
		}
	}()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	ping := time.NewTicker(5 * time.Second)
	defer ping.Stop()
	for {
		if !h.sessions.valid(r) {
			_ = write(serialSocketMessage{Type: "expired"})
			return
		}
		select {
		case message, ok := <-input:
			if !ok {
				return
			}
			if !h.sessions.valid(r) {
				_ = write(serialSocketMessage{Type: "expired"})
				return
			}
			switch {
			case message.kind == websocket.BinaryMessage:
				request.Data = message.data
				reply := call("serial-send")
				request.Data = nil
				if write(serialSocketMessage{Type: "sent", serialReply: reply.Serial, Error: reply.Error}) != nil {
					return
				}
			case message.kind == websocket.TextMessage && string(message.data) == "record-stop":
				reply := call("serial-snapshot")
				if reply.Code == 0 && len(reply.Serial.Events) != 0 {
					request.After = reply.Serial.Events[len(reply.Serial.Events)-1].Sequence
				}
				if write(serialSocketMessage{Type: "record-stopped", serialReply: reply.Serial, Error: reply.Error}) != nil {
					return
				}
			case message.kind == websocket.TextMessage && string(message.data) == "close":
				reply := call("serial-close")
				if reply.Code == 0 || reply.Code == http.StatusNotFound {
					request.Session = ""
				}
				_ = write(serialSocketMessage{Type: "closed", serialReply: reply.Serial, Error: reply.Error})
				return
			default:
				_ = write(serialSocketMessage{Type: "closed", Error: "无效的串口消息。"})
				return
			}
		case <-tick.C:
			reply := call("serial-read")
			if reply.Code != 0 {
				_ = write(serialSocketMessage{Type: "closed", Error: reply.Error})
				return
			}
			if events := reply.Serial.Events; len(events) > 0 {
				request.After = events[len(events)-1].Sequence
				if write(serialSocketMessage{Type: "events", serialReply: reply.Serial}) != nil {
					return
				}
			}
		case <-ping.C:
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(3*time.Second)) != nil {
				return
			}
		}
	}
}
