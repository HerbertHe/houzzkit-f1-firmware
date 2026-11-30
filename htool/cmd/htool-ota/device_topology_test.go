package main

import (
	"strings"
	"testing"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
)

func TestConfirmedBootMustMatchInstalledVersionAndCommit(t *testing.T) {
	installed := fwcheck.Metadata{Version: "firmware-v2", SourceCommit: strings.Repeat("a", 40), Layout: "test-layout"}
	record := controlStatus{Layout: installed.Layout, Protocol: 1, State: "confirmed", ConfirmedVersion: installed.Version,
		SourceCommit: installed.SourceCommit, ConfirmedSequence: 2}
	if !confirmedBootMatches(record, installed, 1) {
		t.Fatal("rejected matching boot state")
	}
	for _, change := range []func(*controlStatus){
		func(s *controlStatus) { s.ConfirmedVersion = "firmware-v1" },
		func(s *controlStatus) { s.SourceCommit = strings.Repeat("b", 40) },
		func(s *controlStatus) { s.State = "writing" },
		func(s *controlStatus) { s.State = "recovering" },
	} {
		c := record
		change(&c)
		if confirmedBootMatches(c, installed, 1) {
			t.Fatalf("accepted mismatched boot state: %+v", c)
		}
	}
}

func TestDeviceTopology(t *testing.T) {
	const boot = "00000000-0000-0000-0000-000000000001"
	const rootfs = "00000000-0000-0000-0000-000000000002"
	const userdata = "00000000-0000-0000-0000-000000000003"
	layout := deviceLayout{
		Boot:     registeredPartition{UUID: boot, Start: 64, Sectors: 512},
		Rootfs:   registeredPartition{UUID: rootfs, Start: 576, Sectors: 4096},
		Userdata: registeredPartition{UUID: userdata, Start: 4672, Sectors: 8192},
	}
	blocks := []blockDevice{
		{Name: "mmcblk0", Type: "disk", Table: "gpt"},
		{Name: "mmcblk0p1", Type: "part", Parent: "mmcblk0", Device: "179:1", UUID: boot},
		{Name: "mmcblk0p2", Type: "part", Parent: "mmcblk0", Device: "179:2", UUID: rootfs},
		{Name: "mmcblk0p3", Type: "part", Parent: "mmcblk0", Device: "179:3", UUID: userdata},
	}
	mounts := []mountedFilesystem{
		{Target: "/", Device: "179:2", Type: "ext4", Root: "/", Opts: "rw"},
		{Target: "/userdata", Device: "179:3", Type: "ext4", Root: "/", Opts: "rw,nodev"},
	}
	if _, err := validateTopology(layout, blocks, mounts); err != nil {
		t.Fatal(err)
	}
	for _, change := range []mountedFilesystem{
		{Target: "/userdata", Device: "179:9", Type: "ext4", Root: "/", Opts: "rw"},
		{Target: "/userdata", Device: "179:3", Type: "ext4", Root: "/other", Opts: "rw"},
		{Target: "/userdata", Device: "179:3", Type: "ext4", Root: "/", Opts: "ro"},
	} {
		if _, err := validateTopology(layout, blocks, []mountedFilesystem{mounts[0], change}); err == nil {
			t.Fatalf("accepted unexpected userdata mount: %+v", change)
		}
	}
	if _, err := validateTopology(layout, append(blocks, blocks[3]), mounts); err == nil {
		t.Fatal("accepted ambiguous PARTUUID")
	}
	layout.Boot.Start++
	if _, err := validateTopology(layout, blocks, mounts); err == nil {
		t.Fatal("accepted overlapping registered partitions")
	}
}
