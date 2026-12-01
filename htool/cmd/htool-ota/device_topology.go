package main

import (
	"errors"
	"fmt"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
	"math"
	"regexp"
	"strings"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
)

const userdataPath = "/userdata"

var partUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
var partitionName = regexp.MustCompile(`^mmcblk[0-9]+p[0-9]+$`)
var diskName = regexp.MustCompile(`^mmcblk[0-9]+$`)

type registeredPartition struct {
	UUID    string `json:"partuuid"`
	Start   uint64 `json:"start_sector"`
	Sectors uint64 `json:"sectors"`
}

type deviceLayout struct {
	Device       otabundle.Device    `json:"device"`
	Boot         registeredPartition `json:"boot"`
	Rootfs       registeredPartition `json:"rootfs"`
	Userdata     registeredPartition `json:"userdata"`
	BootControl  registeredPartition `json:"boot_control"`
	ReserveBytes uint64              `json:"reserve_bytes"`
}

type controlStatus struct {
	Layout            string `json:"layout"`
	Protocol          uint64 `json:"control_protocol"`
	State             string `json:"state"`
	ConfirmedSequence uint64 `json:"confirmed_sequence"`
	ConfirmedVersion  string `json:"confirmed_version"`
	SourceCommit      string `json:"source_commit"`
}

var confirmedCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func confirmedBootMatches(control controlStatus, installed fwcheck.Metadata, protocol uint64) bool {
	return control.State == "confirmed" && control.Protocol == protocol && control.Layout == installed.Layout &&
		control.ConfirmedSequence > 0 && control.ConfirmedVersion != "" && control.ConfirmedVersion == installed.Version &&
		confirmedCommit.MatchString(control.SourceCommit) && control.SourceCommit == installed.SourceCommit
}

type blockDevice struct {
	Name   string `json:"kname"`
	Parent string `json:"pkname"`
	Device string `json:"maj:min"`
	UUID   string `json:"partuuid"`
	Label  string `json:"partlabel"`
	Table  string `json:"pttype"`
	Type   string `json:"type"`
}

type mountedFilesystem struct {
	Target string `json:"target"`
	Device string `json:"maj:min"`
	Type   string `json:"fstype"`
	Root   string `json:"fsroot"`
	Opts   string `json:"options"`
}

// Match registered identities and mounts before measuring capacity. No reads from
// partition contents and no writes or mounts are performed by this diagnostic.
func validateTopology(layout deviceLayout, blocks []blockDevice, mounts []mountedFilesystem) ([3]blockDevice, error) {
	var found [3]blockDevice
	registered := []registeredPartition{layout.Boot, layout.Rootfs, layout.Userdata}
	for i, p := range registered {
		if !partUUID.MatchString(p.UUID) || p.Start == 0 || p.Sectors == 0 ||
			p.Start > math.MaxUint64-p.Sectors || p.Sectors > math.MaxUint64/512 {
			return found, errors.New("invalid registered partition geometry")
		}
		for _, previous := range registered[:i] {
			if strings.EqualFold(previous.UUID, p.UUID) ||
				p.Start < previous.Start+previous.Sectors && previous.Start < p.Start+p.Sectors {
				return found, errors.New("duplicate or overlapping registered partitions")
			}
		}
		for _, b := range blocks {
			if !strings.EqualFold(b.UUID, p.UUID) {
				continue
			}
			if found[i].Name != "" || b.Type != "part" || b.Device == "" || !partitionName.MatchString(b.Name) ||
				!diskName.MatchString(b.Parent) || i > 0 && b.Parent != found[0].Parent {
				return found, errors.New("ambiguous or unexpected OTA partition")
			}
			found[i] = b
		}
		if found[i].Name == "" {
			return found, fmt.Errorf("registered partition %s is missing", p.UUID)
		}
	}
	gpt := false
	for _, b := range blocks {
		if b.Name == found[0].Parent && b.Type == "disk" && b.Table == "gpt" {
			gpt = true
			break
		}
	}
	if !gpt {
		return found, errors.New("the registered eMMC must use GPT")
	}
	root, userdata := false, false
	for _, m := range mounts {
		switch m.Target {
		case "/":
			if root || m.Device != found[1].Device || m.Type != "ext4" || m.Root != "/" {
				return found, errors.New("running root filesystem does not match the registered partition")
			}
			root = true
		case userdataPath:
			if userdata || m.Device != found[2].Device || m.Type != "ext4" || m.Root != "/" ||
				!strings.Contains(","+m.Opts+",", ",rw,") {
				return found, errors.New("userdata is not the registered read-write ext4 filesystem")
			}
			userdata = true
		}
	}
	if !root || !userdata {
		return found, errors.New("active rootfs or userdata mount could not be verified")
	}
	return found, nil
}
