//go:build linux

package main

import (
	"testing"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/fwcheck"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otabundle"
	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/otarecovery"
)

func TestConfirmedRepairCleanupPreservesActiveDeployment(t *testing.T) {
	// Same-version repair means metadata alone cannot distinguish the two deployments.
	installed := fwcheck.Metadata{Board: "houzzkit-force1", Flavor: "ubuntu",
		Version: "houzzkit-firmware-ubuntu-2026_12_02", SourceCommit: "same", Layout: otabundle.DirectoryLayout}
	task := deviceTask{Installed: installed, Candidate: installed, Completed: true, Result: "installed",
		Control: otarecovery.BootRecord{Generation: 2, Phase: otarecovery.BootReady, ConfirmedSequence: 100,
			TrialSequence: 101, ManifestSHA256: [32]byte{1}}}
	current := otarecovery.BootRecord{Generation: 6, Phase: otarecovery.BootConfirmed, ConfirmedSequence: 101}
	obsolete, err := confirmedRepairCleanupID(current, task, installed)
	if err != nil || obsolete != 100 {
		t.Fatalf("obsolete deployment = %d, error = %v", obsolete, err)
	}
	for _, bad := range []otarecovery.BootRecord{
		{Generation: 6, Phase: otarecovery.BootRestored, ConfirmedSequence: 100},
		{Generation: 7, Phase: otarecovery.BootConfirmed, ConfirmedSequence: 101},
		{Generation: 6, Phase: otarecovery.BootConfirmed, ConfirmedSequence: 102},
	} {
		if id, err := confirmedRepairCleanupID(bad, task, installed); err == nil || id != 0 {
			t.Fatalf("inconsistent control record selected deployment %d, error = %v", id, err)
		}
	}
}
