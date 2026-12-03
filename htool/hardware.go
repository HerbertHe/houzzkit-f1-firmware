package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
)

const hardwareSocket = "/run/htool-hardware.sock"
const hardwareStateDir = "/var/lib/htoold-hardware"
const coordinatorDevice = "/dev/ttyUSB0"
const coordinatorAlias = "/dev/zigbee_dongle"

type hardwareRequest struct {
	Operation string         `json:"operation"`
	Serial    *serialRequest `json:"serial,omitempty"`
}

type coordinatorStatus struct {
	State  string `json:"state"`
	Device string `json:"device"`
	Detail string `json:"detail"`
}

type hardwareReply struct {
	Live        *hardwareSnapshot  `json:"live,omitempty"`
	Coordinator *coordinatorStatus `json:"coordinator,omitempty"`
	Serial      *serialReply       `json:"serial,omitempty"`
	Reports     []bootReport       `json:"reports,omitempty"`
	Checking    bool               `json:"checking,omitempty"`
	Code        int                `json:"-"`
	Error       string             `json:"error,omitempty"`
}

type hardwareManager struct {
	sampler        hardwareSampler
	reportMu       sync.Mutex
	serialMu       sync.Mutex
	serialSessions map[string]*assistantSession
	recording      bool
	reportError    string
	stateDir       string
}

func hardwareError(code int, message string) hardwareReply {
	return hardwareReply{Code: code, Error: message}
}

func readHardwareState(path string, out any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return decodeLimitedJSON(f, out, 48<<10)
}

func saveHardwareState(path string, data any) error {
	jsonData, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return atomicWrite(path, jsonData)
}

func inspectCoordinator(device, alias string) coordinatorStatus {
	info, err := os.Lstat(device)
	status := coordinatorStatus{Device: device}
	switch {
	case errors.Is(err, os.ErrNotExist):
		status.State, status.Detail = "missing", "未检测到固定串口"
	case err != nil || info.Mode()&os.ModeCharDevice == 0:
		status.State, status.Detail = "error", "固定路径不可用或不是字符设备"
	default:
		linked, err := os.Stat(alias)
		switch {
		case errors.Is(err, os.ErrNotExist):
			status.State, status.Detail = "waiting", "串口已枚举，正在等待兼容设备名"
		case err != nil || !os.SameFile(info, linked):
			status.State, status.Detail = "error", "兼容设备名未指向固定串口"
		default:
			status.State, status.Detail = "connected", "兼容设备名已生效"
		}
	}
	return status
}

// Allow the device node and compatibility alias to appear before Docker starts.
const coordinatorStartupWait = 10 * time.Second

func waitForCoordinator() coordinatorStatus {
	deadline := time.Now().Add(coordinatorStartupWait)
	for {
		status := inspectCoordinator(coordinatorDevice, coordinatorAlias)
		remaining := time.Until(deadline)
		if (status.State != "missing" && status.State != "waiting") || remaining <= 0 {
			return status
		}
		time.Sleep(min(time.Second, remaining))
	}
}

func notifyHardwareReady() error {
	socket := os.Getenv("NOTIFY_SOCKET")
	if socket == "" {
		return errors.New("missing systemd notification socket")
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write([]byte("READY=1"))
	return err
}

func runHardware(listener net.Listener) error {
	uid, err := webUID()
	if err != nil {
		return err
	}
	stateDir := hardwareStateDir
	if usesUserdataProfile() {
		stateDir = userdataLogs + "/hardware"
	}
	m := &hardwareManager{stateDir: stateDir, recording: true}
	serverErr := make(chan error, 1)
	go func() { serverErr <- m.serveHardware(listener, uid) }()
	go m.recordBoot()
	go monitorStatusLED()
	startup := waitForCoordinator()
	fmt.Fprintf(os.Stderr, "initial zigbee coordinator: %s (%s)\n", startup.State, startup.Device)
	if err := notifyHardwareReady(); err != nil {
		return fmt.Errorf("notify systemd of hardware startup: %w", err)
	}
	go observeCoordinator(startup.State)
	return <-serverErr
}

func (m *hardwareManager) serveHardware(listener net.Listener, uid uint32) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer conn.Close()
			if !isPeer(conn, uid) {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
			var request hardwareRequest
			if decodeJSON(conn, &request) != nil {
				return
			}
			var reply hardwareReply
			switch request.Operation {
			case "coordinator":
				status := inspectCoordinator(coordinatorDevice, coordinatorAlias)
				reply = hardwareReply{Coordinator: &status}
			case "live":
				reply = hardwareReply{Live: m.sampler.sample()}
			case "reports":
				reply = m.reports()
			case "serial-close":
				_ = conn.SetDeadline(time.Now().Add(serialCloseRPCTimeout))
				reply = m.serialOperation(request.Operation, request.Serial)
			case "serial-ports", "serial-open", "serial-read", "serial-send":
				reply = m.serialOperation(request.Operation, request.Serial)
			default:
				reply = hardwareError(400, "操作不受支持。")
			}
			_ = json.NewEncoder(conn).Encode(hardwareEnvelope{Reply: reply, Code: reply.Code})
		}()
	}
}

func observeCoordinator(last string) {
	timer := time.NewTicker(3 * time.Second)
	defer timer.Stop()
	events := hardwareEvents()
	for {
		status := inspectCoordinator(coordinatorDevice, coordinatorAlias)
		if status.State != last {
			fmt.Fprintf(os.Stderr, "zigbee coordinator: %s (%s)\n", status.State, status.Device)
			last = status.State
		}
		select {
		case <-events:
		case <-timer.C:
		}
	}
}

type hardwareEnvelope struct {
	Reply hardwareReply `json:"reply"`
	Code  int           `json:"code"`
}
