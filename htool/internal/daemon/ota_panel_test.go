package daemon

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOTAPanelVersionAndFixedUnit(t *testing.T) {
	for _, version := range []string{"v2.3.0", "2.1.0-beta.1", "v2（本机版本）"} {
		if !supportedPanelVersion(version) {
			t.Errorf("rejected %q", version)
		}
	}
	for _, version := range []string{"1.10.0", "v3.0.0", "v2.0.0/extra", ""} {
		if supportedPanelVersion(version) {
			t.Errorf("accepted %q", version)
		}
	}
	for _, name := range panelUnits {
		unit := panelUnit(name)
		if !slices.Contains(panelUnitLines(unit), "ExecStart=/usr/bin/"+name) {
			t.Fatalf("missing executable for %s", name)
		}
		if slices.Equal(panelUnitLines(unit), panelUnitLines(strings.Replace(unit, "ExecStart=", "ExecStartPre=", 1))) {
			t.Fatalf("accepted changed service command for %s", name)
		}
	}
	if got := filepath.Join("/run/houzzkit-ota/rootfs", panelHold); got != "/run/houzzkit-ota/rootfs/etc/htool/ota-panel-hold" {
		t.Fatalf("offline hold was not placed in candidate root: %s", got)
	}
}
