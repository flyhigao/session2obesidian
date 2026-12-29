//go:build windows

package hostinfo

import (
	"os/exec"
	"strings"
)

func detectNetwork() (string, bool) {
	script := `$route = Get-NetRoute -AddressFamily IPv4 -DestinationPrefix '0.0.0.0/0' -ErrorAction SilentlyContinue | Sort-Object RouteMetric | Select-Object -First 1; if (-not $route) { exit 0 }; $addr = Get-NetIPAddress -InterfaceIndex $route.InterfaceIndex -AddressFamily IPv4 -ErrorAction SilentlyContinue | Where-Object { $_.IPAddress -notlike '169.254.*' } | Select-Object -First 1; $if = Get-NetIPInterface -InterfaceIndex $route.InterfaceIndex -AddressFamily IPv4 -ErrorAction SilentlyContinue; if ($addr) { Write-Output ("{0}|{1}" -f $addr.IPAddress, $if.Dhcp) }`
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		if ip := primaryIPv4Fallback(); ip != "" {
			return ip, false
		}
		return "", false
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "|")
	if len(parts) != 2 {
		if ip := primaryIPv4Fallback(); ip != "" {
			return ip, false
		}
		return "", false
	}
	ip := strings.TrimSpace(parts[0])
	if ip == "" {
		return "", false
	}
	// Get-NetIPInterface.Dhcp is Enabled for DHCP addresses and Disabled for
	// static configuration.
	return ip, strings.EqualFold(strings.TrimSpace(parts[1]), "Disabled")
}
