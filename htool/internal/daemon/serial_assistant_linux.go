//go:build linux

package daemon

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const serialMaxEvents = 128

type assistantSession struct {
	id, owner, port  string
	fd               int
	original         assistantTermios
	lastClient       time.Time
	closing          bool
	next             uint64
	txBytes, rxBytes uint64
	events           []serialEvent
}

func (m *hardwareManager) serialPorts() ([]assistantPort, error) {
	devices, err := serialInventory()
	if err != nil {
		return nil, err
	}
	ports := slices.Clone(assistantPorts)
	cmdline := strings.Fields(textFile("/proc/cmdline", 4096))
	active := strings.Fields(textFile("/sys/class/tty/console/active", 512))
	for i := range ports {
		p := &ports[i]
		p.State = "missing"
		for _, device := range devices {
			if filepath.Base(device.Controller) != p.controller {
				continue
			}
			if p.Node != "" {
				p.State = "ambiguous"
				break
			}
			p.Node, p.device, p.State = device.Path, device, "ready"
			name := filepath.Base(device.Path)
			if name == "ttyS2" ||
				slices.Contains(active, name) || slices.ContainsFunc(cmdline, func(arg string) bool {
				return arg == "console="+name || strings.HasPrefix(arg, "console="+name+",")
			}) {
				p.State = "reserved"
			}
			if m.serialSessions[p.ID] != nil {
				p.State = "busy"
			}
		}
	}
	return ports, nil
}

func (m *hardwareManager) serialOperation(operation string, request *serialRequest) hardwareReply {
	m.serialMu.Lock()
	defer m.serialMu.Unlock()
	if request == nil || request.Owner == "" {
		return hardwareError(400, "无效的串口会话。")
	}
	switch operation {
	case "serial-ports":
		ports, err := m.serialPorts()
		if err != nil {
			return hardwareError(503, "无法核对板载串口。")
		}
		return hardwareReply{Serial: &serialReply{Ports: ports}}
	case "serial-open":
		if request.Settings == nil {
			return hardwareError(400, "请选择串口参数。")
		}
		ports, err := m.serialPorts()
		if err != nil {
			return hardwareError(503, "无法核对板载串口。")
		}
		for _, port := range ports {
			if port.ID != request.Port {
				continue
			}
			if port.State != "ready" {
				return hardwareError(409, "端口已占用、已保留或尚未识别。")
			}
			s, code, err := openAssistantPort(port, *request.Settings)
			if err != nil {
				return hardwareError(code, err.Error())
			}
			s.id, s.owner, s.port, s.lastClient = rand.Text(), request.Owner, port.ID, time.Now()
			if m.serialSessions == nil {
				m.serialSessions = make(map[string]*assistantSession)
			}
			m.serialSessions[port.ID] = s
			log.Printf("serial assistant opened %s (%s)", port.ID, port.Node)
			go m.readAssistantPort(s)
			return hardwareReply{Serial: &serialReply{Session: s.id}}
		}
		return hardwareError(400, "请选择支持的板载串口。")
	}
	s := m.serialSessions[request.Port]
	if s == nil || s.id != request.Session || s.owner != request.Owner {
		return hardwareError(404, "串口会话已结束。")
	}
	switch operation {
	case "serial-read", "serial-snapshot":
		if operation == "serial-snapshot" {
			_ = s.readAvailable()
		}
		s.lastClient = time.Now()
		return hardwareReply{Serial: s.readSince(request.After)}
	case "serial-send":
		if s.closing {
			return hardwareError(409, "串口正在等待发送完成。")
		}
		if len(request.Data) == 0 || len(request.Data) > serialPayloadLimit {
			return hardwareError(400, "每次发送须为 1 至 1024 字节。")
		}
		n, err := syscall.Write(s.fd, request.Data)
		if n > 0 {
			s.append("TX", request.Data[:n])
		}
		if err != nil && n <= 0 {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
				return hardwareError(409, "串口发送缓冲区暂时不可用，请重试。")
			}
			m.releaseAssistantPort(s)
			return hardwareError(503, "发送失败，串口已关闭。")
		}
		return hardwareReply{Serial: &serialReply{Written: n}}
	case "serial-close":
		if s.closing {
			return hardwareError(409, "串口正在等待发送完成。")
		}
		warning := m.disconnectAssistantPort(s)
		reply := s.readSince(request.After)
		reply.CloseWarning = warning
		return hardwareReply{Serial: reply}
	default:
		return hardwareError(400, "串口操作不受支持。")
	}
}

func (s *assistantSession) readSince(after uint64) *serialReply {
	reply := &serialReply{TXBytes: s.txBytes, RXBytes: s.rxBytes}
	index := slices.IndexFunc(s.events, func(event serialEvent) bool { return event.Sequence > after })
	if index >= 0 {
		reply.Events = slices.Clone(s.events[index:])
		reply.Missed = reply.Events[0].Sequence - after - 1
	}
	return reply
}

func (s *assistantSession) append(direction string, data []byte) {
	if direction == "TX" {
		s.txBytes += uint64(len(data))
	} else {
		s.rxBytes += uint64(len(data))
	}
	s.next++
	if len(s.events) == serialMaxEvents {
		copy(s.events, s.events[1:])
		s.events = s.events[:len(s.events)-1]
	}
	s.events = append(s.events, serialEvent{s.next, direction, time.Now().UnixMilli(), slices.Clone(data)})
}

func (m *hardwareManager) readAssistantPort(s *assistantSession) {
	timer := time.NewTicker(40 * time.Millisecond)
	defer timer.Stop()
	for range timer.C {
		m.serialMu.Lock()
		if m.serialSessions[s.port] != s {
			m.serialMu.Unlock()
			return
		}
		if !s.closing && time.Since(s.lastClient) >= serialLifetime {
			m.disconnectAssistantPort(s)
			m.serialMu.Unlock()
			return
		}
		failed := s.readAvailable() != nil
		if failed && !s.closing {
			m.releaseAssistantPort(s)
		}
		m.serialMu.Unlock()
		if failed {
			return
		}
	}
}

// Read at most one polling batch while holding serialMu.
func (s *assistantSession) readAvailable() error {
	var data [512]byte
	for range 4 {
		n, err := syscall.Read(s.fd, data[:])
		if n > 0 {
			s.append("RX", data[:n])
		}
		if err != nil && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			log.Printf("serial assistant read %s: %v", s.port, err)
			return err
		}
		if n < len(data) || err != nil {
			break
		}
	}
	return nil
}

// The caller holds serialMu. Reserve this port while waiting without blocking
// I/O on the other ports. The caller regains the lock before this returns.
func (m *hardwareManager) disconnectAssistantPort(s *assistantSession) string {
	s.closing = true
	m.serialMu.Unlock()
	drainErr := drainAssistantOutput(s.fd)
	m.serialMu.Lock()
	warning := ""
	if drainErr != nil {
		log.Printf("serial assistant drain %s: %v", s.port, drainErr)
		_, _, flushErr := syscall.Syscall(syscall.SYS_IOCTL, uintptr(s.fd), assistantTCFLSH, syscall.TCOFLUSH)
		if flushErr != 0 {
			log.Printf("serial assistant flush %s: %v", s.port, flushErr)
		}
		warning = "串口已断开，部分排队数据可能未发完。"
	}
	// Save buffered RX even if the output drained before the last read tick.
	_ = s.readAvailable()
	if err := m.releaseAssistantPort(s); err != nil {
		warning += "串口原参数恢复失败。"
	}
	return warning
}

func drainAssistantOutput(fd int) error {
	deadline := time.Now().Add(serialDrainTimeout)
	for {
		var queued, lineStatus int32
		if err := serialIOCTL(fd, syscall.TIOCOUTQ, unsafe.Pointer(&queued)); err != nil {
			return err
		}
		if queued == 0 {
			// The software queue can empty while the UART is still transmitting.
			if err := serialIOCTL(fd, syscall.TIOCSERGETLSR, unsafe.Pointer(&lineStatus)); err != nil {
				return err
			}
			if lineStatus&syscall.TIOCSER_TEMT != 0 {
				return nil
			}
		}
		if !time.Now().Before(deadline) {
			return syscall.ETIMEDOUT
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (m *hardwareManager) releaseAssistantPort(s *assistantSession) error {
	err := serialIOCTL(s.fd, assistantTCSETS2, unsafe.Pointer(&s.original))
	if err != nil {
		log.Printf("serial assistant restore settings %s: %v", s.port, err)
	}
	_ = serialIOCTL(s.fd, syscall.TIOCNXCL, nil)
	_ = syscall.Close(s.fd)
	delete(m.serialSessions, s.port)
	log.Printf("serial assistant closed %s", s.port)
	return err
}

// The BSP uses the kernel's asm-generic termios2 ABI. Its 19 control
// characters and explicit speeds differ from the libc syscall.Termios layout.
type assistantTermios struct {
	Iflag, Oflag, Cflag, Lflag uint32
	line                       uint8
	cc                         [19]uint8
	Ispeed, Ospeed             uint32
}

const (
	assistantTCGETS2 = 0x802c542a
	assistantTCSETS2 = 0x402c542b
	// Linux uses the same TCFLSH ioctl on AMD64 and ARM64; syscall omits it on AMD64.
	assistantTCFLSH = 0x540b
	assistantBOTHER = 0x1000
	assistantCMSPAR = 0x40000000
)

func serialTermios(settings serialSettings) assistantTermios {
	baud := uint32(settings.Baud)
	t := assistantTermios{Cflag: assistantBOTHER | syscall.CLOCAL | syscall.CREAD, Ispeed: baud, Ospeed: baud}
	t.Cflag |= [...]uint32{syscall.CS6, syscall.CS7, syscall.CS8}[settings.DataBits-6]
	if settings.StopBits == 2 {
		t.Cflag |= syscall.CSTOPB
	}
	if settings.Parity != "none" {
		t.Cflag |= syscall.PARENB
		t.Iflag = syscall.INPCK | syscall.IGNPAR
	}
	if settings.Parity == "odd" || settings.Parity == "mark" {
		t.Cflag |= syscall.PARODD
	}
	if settings.Parity == "mark" || settings.Parity == "space" {
		t.Cflag |= assistantCMSPAR
	}
	return t
}

func (t assistantTermios) accepts(configured assistantTermios) bool {
	// Drivers can encode standard speeds as Bnnn and round a custom speed.
	const framing = syscall.CSIZE | syscall.CSTOPB | syscall.PARENB | syscall.PARODD | assistantCMSPAR
	withinTolerance := func(actual, requested uint32) bool {
		return actual*100 >= requested*98 && actual*100 <= requested*102
	}
	return t.Cflag&framing == configured.Cflag&framing && t.Iflag == configured.Iflag &&
		withinTolerance(t.Ispeed, configured.Ispeed) && withinTolerance(t.Ospeed, configured.Ospeed)
}

func serialIOCTL(fd int, command uint, pointer unsafe.Pointer) error {
	_, _, err := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(command), uintptr(pointer))
	if err != 0 {
		return err
	}
	return nil
}

func openAssistantPort(port assistantPort, settings serialSettings) (*assistantSession, int, error) {
	if !settings.valid() {
		return nil, 400, errors.New("串口参数不受支持。")
	}
	configured := serialTermios(settings)
	node := filepath.Base(port.Node)
	expected := textFile(filepath.Join("/sys/class/tty", node, "dev"), 40)
	controller, err := filepath.EvalSymlinks(filepath.Join("/sys/class/tty", node, "device/of_node"))
	var info syscall.Stat_t
	if err != nil || controller != port.device.Controller || syscall.Lstat(port.Node, &info) != nil ||
		info.Mode&syscall.S_IFMT != syscall.S_IFCHR || linuxDeviceNumber(uint64(info.Rdev)) != expected {
		return nil, 409, errors.New("串口身份已变化，请刷新列表。")
	}
	device := info.Rdev
	if serialHeldByOtherProcess(uint64(device)) {
		return nil, 409, errors.New("串口正在被宿主进程或容器使用，请先释放。")
	}
	fd, err := syscall.Open(port.Node, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, 409, fmt.Errorf("无法打开串口：%w", err)
	}
	s := &assistantSession{fd: fd}
	success := false
	defer func() {
		if !success {
			_ = syscall.Close(fd)
		}
	}()
	if syscall.Fstat(fd, &info) != nil || info.Mode&syscall.S_IFMT != syscall.S_IFCHR || info.Rdev != device {
		return nil, 409, errors.New("串口身份已变化，请刷新列表。")
	}
	if err := serialIOCTL(fd, syscall.TIOCEXCL, nil); err != nil {
		return nil, 409, fmt.Errorf("无法独占串口：%w", err)
	}
	defer func() {
		if !success {
			_ = serialIOCTL(fd, syscall.TIOCNXCL, nil)
		}
	}()
	if serialHeldByOtherProcess(uint64(info.Rdev)) {
		return nil, 409, errors.New("串口正在被宿主进程或容器使用，请先释放。")
	}
	if err := serialIOCTL(fd, assistantTCGETS2, unsafe.Pointer(&s.original)); err != nil {
		return nil, 503, fmt.Errorf("无法读取串口参数：%w", err)
	}
	if err := serialIOCTL(fd, assistantTCSETS2, unsafe.Pointer(&configured)); err != nil {
		return nil, 400, fmt.Errorf("设备不支持所选串口参数：%w", err)
	}
	var actual assistantTermios
	if err := serialIOCTL(fd, assistantTCGETS2, unsafe.Pointer(&actual)); err != nil ||
		!actual.accepts(configured) {
		_ = serialIOCTL(fd, assistantTCSETS2, unsafe.Pointer(&s.original))
		return nil, 400, errors.New("驱动未接受所选串口参数。")
	}
	success = true
	return s, 0, nil
}

func serialHeldByOtherProcess(device uint64) bool {
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return true
	}
	self := strconv.Itoa(os.Getpid())
	for _, process := range processes {
		pid := process.Name()
		if _, err := strconv.Atoi(pid); err != nil || pid == self {
			continue
		}
		dir := filepath.Join("/proc", pid, "fd")
		handles, err := os.ReadDir(dir)
		if err != nil {
			continue // Process may exit while the inventory is read.
		}
		for _, handle := range handles {
			var info syscall.Stat_t
			if syscall.Stat(filepath.Join(dir, handle.Name()), &info) == nil &&
				info.Mode&syscall.S_IFMT == syscall.S_IFCHR && uint64(info.Rdev) == device {
				return true
			}
		}
	}
	return false
}
