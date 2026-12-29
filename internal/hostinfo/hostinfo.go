// Package hostinfo detects the local host identity used for readable device
// names. The display name is the hostname plus an IPv4 suffix: static addresses
// use the full IPv4 address, while DHCP addresses use only the first three
// octets because the last octet may change across leases.
package hostinfo

import (
	"net"
	"os"
	"strconv"
	"strings"
)

// Info describes the local host identity.
type Info struct {
	Hostname  string
	IPAddress string
	IPStatic  bool
}

// DisplayName returns the concise device display name. Static IPv4 addresses
// are appended in full; DHCP addresses append only their first three octets.
func (i Info) DisplayName() string {
	return DisplayName(i.Hostname, i.IPAddress, i.IPStatic)
}

// Detect inspects the current host.
func Detect() Info {
	hostname, err := os.Hostname()
	if err != nil {
		hostname = ""
	}
	hostname = strings.TrimSpace(strings.TrimSuffix(hostname, "."))
	ip, nonDHCP := detectNetwork()
	if ip == "" {
		nonDHCP = false
	}
	return Info{Hostname: hostname, IPAddress: ip, IPStatic: nonDHCP}
}

// CurrentDisplayName returns Detect().DisplayName().
func CurrentDisplayName() string {
	return Detect().DisplayName()
}

// DisplayName builds a hostname[-ip] display name for a valid IPv4 address.
// static/non-DHCP addresses use the full address; DHCP addresses use only the
// first three octets so a changing lease suffix does not destabilize the name.
func DisplayName(hostname, ip string, nonDHCP bool) string {
	hostname = strings.TrimSpace(strings.TrimSuffix(hostname, "."))
	if hostname == "" {
		hostname = "device"
	}
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return hostname
	}
	parsed := net.ParseIP(ip)
	if parsed == nil || parsed.To4() == nil {
		return hostname
	}
	ip4 := parsed.To4()
	suffix := ip4.String()
	if !nonDHCP {
		suffix = strconv.Itoa(int(ip4[0])) + "." + strconv.Itoa(int(ip4[1])) + "." + strconv.Itoa(int(ip4[2]))
	}
	if strings.HasSuffix(strings.ToLower(hostname), "-"+suffix) {
		return hostname
	}
	return hostname + "-" + suffix
}

// primaryIPv4FromInterface returns the first global unicast IPv4 address on
// the named interface.
func primaryIPv4FromInterface(name string) string {
	if strings.TrimSpace(name) == "" {
		return ""
	}
	iface, err := net.InterfaceByName(name)
	if err != nil || iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
		return ""
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	return firstGlobalIPv4(addrs)
}

// primaryIPv4Fallback returns the first global unicast IPv4 address on any up,
// non-loopback interface.
func primaryIPv4Fallback() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		if ip := firstGlobalIPv4(addrs); ip != "" {
			return ip
		}
	}
	return ""
}

func firstGlobalIPv4(addrs []net.Addr) string {
	for _, addr := range addrs {
		var ip net.IP
		switch v := addr.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		ip4 := ip.To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() || ip4.IsMulticast() {
			continue
		}
		return ip4.String()
	}
	return ""
}
