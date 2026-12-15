package otarecovery

import "testing"

func TestRuntimeHoldGuardsSourceAndCurrentDeployment(t *testing.T) {
	valid := RuntimeHold{Deployment: 18, Retained: []uint64{10, 17}, DataSource: 10, Reason: "docker-root", Manual: true}
	if err := valid.Validate(); err != nil || !valid.Protects(10) || !valid.Protects(17) || valid.Protects(18) {
		t.Fatalf("valid recovery state: %+v %v", valid, err)
	}
	for _, state := range []RuntimeHold{
		{Deployment: 18, Retained: []uint64{18}, Reason: "ssd"},
		{Deployment: 18, Retained: []uint64{17, 17}, Reason: "ssd"},
		{Deployment: 18, Retained: []uint64{17, 16}, Reason: "inventory"},
		{Deployment: 18, Retained: []uint64{17}, DataSource: 10, Reason: "docker-root"},
		{Deployment: 18, Retained: []uint64{17}, DataSource: 17, Reason: "inventory"},
		{Deployment: 18, Reason: "config"},
	} {
		if err := state.Validate(); err == nil {
			t.Errorf("accepted invalid recovery state %+v", state)
		}
	}
}
