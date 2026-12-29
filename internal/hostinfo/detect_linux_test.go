//go:build linux

package hostinfo

import "testing"

func TestParseLinuxDefaultRoute(t *testing.T) {
	base := "default via 192.168.2.1 dev eth0 proto static onlink\n"
	iface, ip, proto, ok := parseLinuxDefaultRoute(base)
	if !ok || iface != "eth0" || ip != "" || proto != "static" {
		t.Fatalf("parse static route: iface=%q ip=%q proto=%q ok=%v", iface, ip, proto, ok)
	}
	iface, ip, proto, ok = parseLinuxDefaultRoute("default via 10.0.0.1 dev wlan0 proto dhcp src 10.0.0.25 metric 600\n")
	if !ok || iface != "wlan0" || ip != "10.0.0.25" || proto != "dhcp" {
		t.Fatalf("parse dhcp route: iface=%q ip=%q proto=%q ok=%v", iface, ip, proto, ok)
	}
	if _, _, _, ok = parseLinuxDefaultRoute("192.168.2.0/24 dev eth0\n"); ok {
		t.Fatal("parseLinuxDefaultRoute accepted a non-default route")
	}
}
