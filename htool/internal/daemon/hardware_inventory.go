package daemon

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type boardSerialDevice struct {
	Path       string
	Controller string
}

var boardSerialName = regexp.MustCompile(`^ttyS[0-9]+$`)

func textFile(path string, limit int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, limit)
	n, _ := f.Read(buf)
	return strings.TrimSpace(string(buf[:n]))
}

func serialInventory() ([]boardSerialDevice, error) {
	board := strings.Join(strings.FieldsFunc(textFile("/proc/device-tree/compatible", 512),
		func(r rune) bool { return r == 0 }), ",")
	if !isForce1(board) {
		return nil, nil
	}
	entries, err := os.ReadDir("/sys/class/tty")
	if err != nil {
		return nil, err
	}
	var devices []boardSerialDevice
	for _, entry := range entries {
		name := entry.Name()
		if !boardSerialName.MatchString(name) {
			continue
		}
		node := filepath.Join("/dev", name)
		info, err := os.Lstat(node)
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			continue
		}
		sys := filepath.Join("/sys/class/tty", name)
		if !sameDeviceNumber(info, textFile(filepath.Join(sys, "dev"), 40)) {
			continue
		}
		controller, err := filepath.EvalSymlinks(filepath.Join(sys, "device", "of_node"))
		if err == nil {
			devices = append(devices, boardSerialDevice{Path: node, Controller: controller})
		}
	}
	return devices, nil
}
