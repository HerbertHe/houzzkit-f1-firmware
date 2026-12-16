//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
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

func TestRecoveryCleanupAfterRollback(t *testing.T) {
	old := fwcheck.Metadata{Board: "houzzkit-force1", Flavor: "ubuntu",
		Version: "houzzkit-firmware-ubuntu-2026_12_02", SourceCommit: "base", Layout: otabundle.DirectoryLayout}
	candidate := old
	candidate.SourceCommit = "candidate"
	task := deviceTask{Installed: old, Candidate: candidate,
		Control: otarecovery.BootRecord{Generation: 10, Phase: otarecovery.BootReady, ConfirmedSequence: 100,
			TrialSequence: 101, ManifestSHA256: [32]byte{1}}}
	confirmed := otarecovery.BootRecord{Generation: 9, Phase: otarecovery.BootConfirmed, ConfirmedSequence: 100}
	for _, generation := range []uint32{9, 11} {
		confirmed.Generation = generation
		if id, err := recoveryCleanupID(confirmed, task, old); err != nil || id != 101 {
			t.Fatalf("interrupted handoff selected %d at generation %d: %v", id, generation, err)
		}
	}
	task.Completed, task.Result = true, "trial-failed"
	restored := task.Control
	restored.Generation, restored.Phase = 15, otarecovery.BootRestored
	if id, err := recoveryCleanupID(restored, task, old); err != nil || id != 101 {
		t.Fatalf("completed rollback selected %d: %v", id, err)
	}
	confirmed.Generation = 16
	if id, err := recoveryCleanupID(confirmed, task, old); err != nil || id != 101 {
		t.Fatalf("cleanup retry after confirming predecessor selected %d: %v", id, err)
	}
	confirmed.Generation = 9
	if id, err := recoveryCleanupID(confirmed, task, old); err == nil || id != 0 {
		t.Fatalf("stale completed task selected %d: %v", id, err)
	}
	if id, err := recoveryCleanupID(restored, task, candidate); err == nil || id != 0 {
		t.Fatalf("wrong predecessor metadata selected %d: %v", id, err)
	}
	restored.ManifestSHA256[0]++
	if id, err := recoveryCleanupID(restored, task, old); err == nil || id != 0 {
		t.Fatalf("unrelated rollback record selected %d: %v", id, err)
	}
}

func TestRemoveObsoleteDeploymentTreesRetriesPartialCleanup(t *testing.T) {
	var trees []obsoleteDeploymentTree
	var active []string
	for _, partition := range []string{"system", "boot"} {
		dir := filepath.Join(t.TempDir(), partition, "deployments")
		old := filepath.Join(dir, "100")
		current := filepath.Join(dir, "101")
		for _, path := range []string{old, current} {
			if err := os.MkdirAll(path, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "data"), []byte("example"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		trees = append(trees, obsoleteDeploymentTree{dir: dir, paths: []string{old}})
		active = append(active, current)
	}
	// An interruption left only the boot partition's obsolete tree behind.
	if err := removeObsoleteDeploymentTrees(trees[:1]); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := removeObsoleteDeploymentTrees(trees); err != nil {
			t.Fatal(err)
		}
	}
	for _, tree := range trees {
		if _, err := os.Lstat(tree.paths[0]); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("obsolete deployment still exists or cannot be read: %v", err)
		}
	}
	for _, path := range active {
		if _, err := os.Stat(filepath.Join(path, "data")); err != nil {
			t.Fatalf("current deployment was affected: %v", err)
		}
	}
}
