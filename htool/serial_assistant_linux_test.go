//go:build linux

package main

import (
	"syscall"
	"testing"
	"unsafe"
)

func TestAssistantTermiosOriginalOptions(t *testing.T) {
	if size := unsafe.Sizeof(assistantTermios{}); size != 44 {
		t.Fatalf("kernel termios2 ABI size = %d, want 44", size)
	}
	if !serialConfig.Defaults.valid() {
		t.Fatal("default serial settings are outside the option list")
	}
	settings := serialSettings{Baud: 128000, DataBits: 6, Parity: "mark", StopBits: 2}
	if !settings.valid() {
		t.Fatal("original extended serial settings should be selectable")
	}
	config := serialTermios(settings)
	wantFlags := uint32(syscall.CS6 | syscall.CSTOPB | syscall.PARENB | syscall.PARODD | assistantCMSPAR)
	if config.Cflag&wantFlags != wantFlags || config.Ospeed != 128000 || config.Iflag != syscall.INPCK|syscall.IGNPAR {
		t.Fatalf("extended serial settings were not applied: %+v", config)
	}
	actual := config
	actual.Cflag &^= assistantCMSPAR
	if actual.accepts(config) {
		t.Fatal("driver dropping Mark parity was not detected")
	}
	actual = config
	actual.Ispeed, actual.Ospeed = 115200, 115200
	if actual.accepts(config) {
		t.Fatal("driver falling back to 115200 was not detected")
	}
}

func TestAssistantByteCountsSurviveRecordEviction(t *testing.T) {
	s := &assistantSession{}
	s.append("TX", []byte{0, 128, 255})
	for range serialMaxEvents {
		s.append("RX", []byte{128, 255})
	}
	report := s.readSince(0)
	if report.TXBytes != 3 || report.RXBytes != 2*serialMaxEvents || report.Missed != 1 ||
		len(report.Events) != serialMaxEvents || report.Events[0].Data[1] != 255 || report.Events[0].At <= 0 {
		t.Fatalf("unexpected byte counts, sequence, or timestamp: tx=%d rx=%d missed=%d records=%d",
			report.TXBytes, report.RXBytes, report.Missed, len(report.Events))
	}
}
