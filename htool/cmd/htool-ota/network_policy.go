package main

import "net/netip"

type managementAddress struct {
	Interface string     `json:"interface"`
	IP        netip.Addr `json:"ip"`
	Dynamic   bool       `json:"dynamic"`
}

var directConnectIP = netip.MustParseAddr("192.168.55.1")

func restoredManagementPath(before, after []managementAddress) bool {
	if len(before) == 0 {
		return true
	}
	for _, previous := range before {
		for _, current := range after {
			if previous.Interface != current.Interface {
				continue
			}
			if current.IP == previous.IP || previous.Dynamic && current.Dynamic &&
				previous.IP.Is4() == current.IP.Is4() && current.IP != directConnectIP {
				return true
			}
		}
	}
	return false
}

type managementRoute struct {
	Interface string `json:"interface"`
	Family    string `json:"family"`
}

type managementNetwork struct {
	Routes []managementRoute `json:"default_routes,omitempty"`
	DNS    bool              `json:"dns,omitempty"`
}

func (before managementNetwork) restored(after managementNetwork) bool {
	families := make(map[string]bool)
	for _, route := range before.Routes {
		families[route.Family] = true
	}
	// DHCP can replace the gateway or prefer the other management port.
	for _, route := range after.Routes {
		delete(families, route.Family)
	}
	return len(families) == 0 && (!before.DNS || after.DNS)
}
