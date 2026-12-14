package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOTAFirewallFilesDistinguishStockAndLocalChanges(t *testing.T) {
	etc, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stock := []byte("stock nftables configuration\n")
	sum := sha256.Sum256(stock)
	defaults := map[string]string{"nftables.conf": hex.EncodeToString(sum[:])}
	nft := filepath.Join(etc, "nftables.conf")
	write := func(path string, content []byte) {
		t.Helper()
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(nft, stock)
	if err := checkOTAFirewallFiles(etc, defaults); err != nil {
		t.Fatalf("unchanged stock firewall file blocked OTA: %v", err)
	}
	write(nft, []byte("modified\n"))
	if err := checkOTAFirewallFiles(etc, defaults); err == nil || !strings.Contains(err.Error(), "/etc/nftables.conf") {
		t.Fatalf("changed nftables file was not reported: %v", err)
	}
	if err := os.Remove(nft); err != nil {
		t.Fatal(err)
	}
	if err := checkOTAFirewallFiles(etc, defaults); err == nil || !strings.Contains(err.Error(), "已删除") {
		t.Fatalf("deleted stock file was not reported: %v", err)
	}
	write(nft, stock)
	ufw := filepath.Join(etc, "ufw")
	if err := os.Mkdir(ufw, 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(ufw, "user.rules"), []byte("local policy\n"))
	if err := checkOTAFirewallFiles(etc, defaults); err == nil || !strings.Contains(err.Error(), "/etc/ufw/user.rules") {
		t.Fatalf("saved UFW policy was not reported: %v", err)
	}
}
