package daemon

import (
	"slices"
	"strings"
	"time"
)

const serialLifetime = 15 * time.Second
const serialPayloadLimit = 1024

// Leave time for the hardware helper to restore the port and return its result.
const serialDrainTimeout = 45 * time.Second
const serialCloseRPCTimeout = 50 * time.Second

type assistantPort struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Node       string `json:"node,omitempty"`
	State      string `json:"state"`
	controller string
	device     boardSerialDevice
}

var assistantPorts = []assistantPort{
	{ID: "rs232-1", Label: "J22 · RS232 M1", controller: "serial@fe680000"},
	{ID: "rs232-2", Label: "J22 · RS232 M2", controller: "serial@fe6d0000"},
	{ID: "rs485", Label: "J22 · RS485", controller: "serial@fe6b0000"},
}

func isForce1(board string) bool {
	return strings.Contains(","+board+",", ",rockchip,rk3568-rzw03,")
}

type serialSettings struct {
	Baud     int    `json:"baud"`
	DataBits int    `json:"dataBits"`
	Parity   string `json:"parity"`
	StopBits int    `json:"stopBits"`
}

type assistantConfig struct {
	DefaultPort string         `json:"defaultPort"`
	Defaults    serialSettings `json:"defaults"`
	Baud        []int          `json:"baud"`
	DataBits    []int          `json:"dataBits"`
	Parity      []string       `json:"parity"`
	StopBits    []int          `json:"stopBits"`
}

var serialConfig = assistantConfig{
	DefaultPort: "rs232-1",
	Defaults:    serialSettings{Baud: 9600, DataBits: 8, Parity: "none", StopBits: 1},
	Baud:        []int{300, 600, 1200, 4800, 9600, 14400, 19200, 38400, 56000, 57600, 115200, 128000},
	DataBits:    []int{6, 7, 8},
	Parity:      []string{"none", "odd", "even", "mark", "space"},
	StopBits:    []int{1, 2},
}

func (s serialSettings) valid() bool {
	return slices.Contains(serialConfig.Baud, s.Baud) && slices.Contains(serialConfig.DataBits, s.DataBits) &&
		slices.Contains(serialConfig.StopBits, s.StopBits) && slices.Contains(serialConfig.Parity, s.Parity)
}

type serialRequest struct {
	Port     string          `json:"port,omitempty"`
	Session  string          `json:"session,omitempty"`
	Owner    string          `json:"owner,omitempty"`
	Settings *serialSettings `json:"settings,omitempty"`
	Data     []byte          `json:"data,omitempty"`
	After    uint64          `json:"after,omitempty"`
}

type serialEvent struct {
	Sequence  uint64 `json:"sequence"`
	Direction string `json:"direction"`
	At        int64  `json:"at"`
	Data      []byte `json:"data"`
}

type serialReply struct {
	TXBytes      uint64          `json:"txBytes,omitempty"`
	RXBytes      uint64          `json:"rxBytes,omitempty"`
	Ports        []assistantPort `json:"ports,omitempty"`
	Session      string          `json:"session,omitempty"`
	Events       []serialEvent   `json:"events,omitempty"`
	Missed       uint64          `json:"missed,omitempty"`
	Written      int             `json:"written,omitempty"`
	CloseWarning string          `json:"closeWarning,omitempty"`
}
