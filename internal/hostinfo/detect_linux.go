//go:build linux

package hostinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// detectNetwork returns the primary IPv4 address and whether it appears to be
// statically configured (i.e. not obtained through DHCP).
func detectNetwork() (string, bool) {
	iface, ip, proto, routeOK := linuxDefaultRoute()
	if ip == "" && iface != "" {
		ip = primaryIPv4FromInterface(iface)
	}
	if ip == "" {
		ip = primaryIPv4Fallback()
	}
	if ip == "" {
		return "", false
	}
	if strings.EqualFold(proto, "dhcp") {
		return ip, false
	}
	if linuxLeaseContainsIP(ip) {
		return ip, false
	}
	if routeOK || proto != "" {
		return ip, true
	}
	// No usable default-route information; a lease match would have caught
	// the common DHCP cases above. Treat the address as non-DHCP.
	return ip, true
}

func linuxDefaultRoute() (iface, ip, proto string, ok bool) {
	out, err := exec.Command("ip", "-4", "route", "show", "default").Output()
	if err != nil {
		return "", "", "", false
	}
	return parseLinuxDefaultRoute(string(out))
}

// parseLinuxDefaultRoute extracts dev, src and proto from `ip -4 route show
// default` output.
func parseLinuxDefaultRoute(out string) (iface, ip, proto string, ok bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "default" {
			continue
		}
		for i := 1; i < len(fields); i++ {
			switch fields[i] {
			case "dev":
				if i+1 < len(fields) {
					iface = fields[i+1]
				}
			case "src":
				if i+1 < len(fields) {
					ip = fields[i+1]
				}
			case "proto":
				if i+1 < len(fields) {
					proto = fields[i+1]
				}
			}
		}
		return iface, ip, proto, true
	}
	return "", "", "", false
}

var defaultLeaseGlobs = []string{
	"/var/lib/dhcp/dhclient*.lease*",
	"/var/lib/dhcp/dhcpd.leases*",
	"/var/lib/NetworkManager/*.lease",
	"/run/NetworkManager/*.lease",
	"/var/lib/systemd/network/leases/*",
	"/run/systemd/netif/leases/*",
	"/var/lib/dhcpcd/*.lease",
	"/run/dhcpcd/*.lease",
}

func linuxLeaseContainsIP(ip string) bool {
	var paths []string
	for _, pattern := range defaultLeaseGlobs {
		matches, _ := filepath.Glob(pattern)
		paths = append(paths, matches...)
	}
	return leaseFilesContainIP(paths, ip)
}

// leaseFilesContainIP reports whether any regular lease file mentions ip as a
// complete address.
func leaseFilesContainIP(paths []string, ip string) bool {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return false
	}
	pattern := regexp.MustCompile(`(^|[^0-9.])` + regexp.QuoteMeta(ip) + `([^0-9.]|$)`)
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if pattern.Match(data) {
			return true
		}
	}
	return false
}
