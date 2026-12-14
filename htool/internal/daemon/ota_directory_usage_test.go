package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEMMCUsageIncludesUnallocatedBytes(t *testing.T) {
	path := t.TempDir()
	for name, content := range map[string]string{
		"size":                "1000\n",
		"mmcblk0p1/partition": "1\n",
		"mmcblk0p1/size":      "80\n",
		"mmcblk0p1/uevent":    "PARTNAME=boot:bootable\n",
		"mmcblk0p2/partition": "2\n",
		"mmcblk0p2/size":      "900\n",
		"mmcblk0p2/uevent":    "PARTNAME=rootfs\n",
		"mmcblk0boot0/size":   "80\n",
	} {
		absolute := filepath.Join(path, name)
		if err := os.MkdirAll(filepath.Dir(absolute), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	usage, err := readEMMCUsage(path)
	if err != nil || usage.Bytes != 512000 || len(usage.Partitions) != 3 ||
		usage.Partitions[0] != (emmcPartitionUsage{"boot", 40960}) ||
		usage.Partitions[2] != (emmcPartitionUsage{"预留及未分配", 10240}) {
		t.Fatalf("unexpected eMMC partition usage: %+v, %v", usage, err)
	}
}
