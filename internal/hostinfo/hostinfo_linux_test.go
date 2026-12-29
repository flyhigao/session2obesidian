//go:build linux

package hostinfo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLeaseFilesContainIP(t *testing.T) {
	dir := t.TempDir()
	matching := filepath.Join(dir, "dhclient.eth0.leases")
	if err := os.WriteFile(matching, []byte("lease {\n  fixed-address 192.168.2.97;\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(dir, "other.lease")
	if err := os.WriteFile(unrelated, []byte("address 192.168.2.970\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !leaseFilesContainIP([]string{matching}, "192.168.2.97") {
		t.Fatal("expected matching lease file to contain IP")
	}
	if leaseFilesContainIP([]string{unrelated}, "192.168.2.97") {
		t.Fatal("leaseFilesContainIP matched an address with a shared prefix")
	}
	if leaseFilesContainIP([]string{filepath.Join(dir, "missing")}, "192.168.2.97") {
		t.Fatal("missing lease file should not match")
	}
}
