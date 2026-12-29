package hostinfo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDisplayName(t *testing.T) {
	cases := []struct {
		name     string
		hostname string
		ip       string
		nonDHCP  bool
		want     string
	}{
		{name: "dhcp", hostname: "laptop", ip: "192.168.1.50", nonDHCP: false, want: "laptop-192.168.1"},
		{name: "dhcp private prefix", hostname: "laptop", ip: "10.0.0.8", nonDHCP: false, want: "laptop-10.0.0"},
		{name: "dhcp already suffixed", hostname: "laptop-192.168.1", ip: "192.168.1.51", nonDHCP: false, want: "laptop-192.168.1"},
		{name: "static", hostname: "lxd-ubu2204", ip: "192.168.2.97", nonDHCP: true, want: "lxd-ubu2204-192.168.2.97"},
		{name: "already suffixed", hostname: "lxd-ubu2204-192.168.2.97", ip: "192.168.2.97", nonDHCP: true, want: "lxd-ubu2204-192.168.2.97"},
		{name: "empty hostname", hostname: "", ip: "10.0.0.5", nonDHCP: true, want: "device-10.0.0.5"},
		{name: "trailing dot", hostname: "host.example.", ip: "10.0.0.5", nonDHCP: true, want: "host.example-10.0.0.5"},
		{name: "missing ip", hostname: "host", ip: "", nonDHCP: true, want: "host"},
		{name: "invalid ip", hostname: "host", ip: "not-an-ip", nonDHCP: true, want: "host"},
		{name: "ipv6 not appended", hostname: "host", ip: "2001:db8::1", nonDHCP: true, want: "host"},
		{name: "spaces trimmed", hostname: "  host  ", ip: " 10.0.0.5 ", nonDHCP: true, want: "host-10.0.0.5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DisplayName(tc.hostname, tc.ip, tc.nonDHCP); got != tc.want {
				t.Fatalf("DisplayName(%q,%q,%v)=%q want %q", tc.hostname, tc.ip, tc.nonDHCP, got, tc.want)
			}
			info := Info{Hostname: tc.hostname, IPAddress: tc.ip, IPStatic: tc.nonDHCP}
			if got := info.DisplayName(); got != tc.want {
				t.Fatalf("Info.DisplayName()=%q want %q", got, tc.want)
			}
		})
	}
}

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
