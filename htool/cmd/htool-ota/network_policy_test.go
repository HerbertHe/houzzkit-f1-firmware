package main

import (
	"net/netip"
	"testing"
)

func TestRestoredManagementPath(t *testing.T) {
	static := managementAddress{"eno1", netip.MustParseAddr("10.0.0.10"), false}
	dhcp := managementAddress{"eno2", netip.MustParseAddr("10.0.0.20"), true}
	newLease := managementAddress{"eno2", netip.MustParseAddr("10.0.0.21"), true}
	fallback := managementAddress{"eno1", directConnectIP, false}
	for _, tc := range []struct {
		name          string
		before, after []managementAddress
		want          bool
	}{
		{"kept static address", []managementAddress{static}, []managementAddress{static}, true},
		{"wrong interface with old IP", []managementAddress{static}, []managementAddress{{"eno2", static.IP, false}}, false},
		{"fallback cannot confirm a missing LAN address", []managementAddress{static}, []managementAddress{fallback}, false},
		{"changed DHCP lease", []managementAddress{dhcp}, []managementAddress{newLease}, true},
		{"direct connection", []managementAddress{fallback}, []managementAddress{fallback}, true},
		{"no previous link", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := restoredManagementPath(tc.before, tc.after); got != tc.want {
				t.Fatalf("restoredManagementPath = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRestoredManagementNetwork(t *testing.T) {
	v4 := managementRoute{"eno1", "4"}
	v6 := managementRoute{"eno1", "6"}
	for _, tc := range []struct {
		name          string
		before, after managementNetwork
		want          bool
	}{
		{"direct connect", managementNetwork{}, managementNetwork{}, true},
		{"new default interface", managementNetwork{[]managementRoute{v4}, true}, managementNetwork{[]managementRoute{{"eno2", "4"}}, true}, true},
		{"lost route", managementNetwork{[]managementRoute{v4}, false}, managementNetwork{}, false},
		{"lost one family", managementNetwork{[]managementRoute{v4, v6}, true}, managementNetwork{[]managementRoute{v4}, true}, false},
		{"lost DNS", managementNetwork{[]managementRoute{v4}, true}, managementNetwork{[]managementRoute{v4}, false}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.before.restored(tc.after); got != tc.want {
				t.Fatalf("restored = %v, want %v", got, tc.want)
			}
		})
	}
}
