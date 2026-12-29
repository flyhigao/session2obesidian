//go:build darwin

package hostinfo

import (
	"bytes"
	"os/exec"
	"strings"
)

func detectNetwork() (string, bool) {
	iface := darwinDefaultInterface()
	ip := ""
	if iface != "" {
		ip = primaryIPv4FromInterface(iface)
	}
	if ip == "" {
		ip = primaryIPv4Fallback()
	}
	if ip == "" {
		return "", false
	}
	if iface == "" {
		return ip, true
	}
	out, err := exec.Command("ipconfig", "getpacket", iface).Output()
	if err == nil && len(bytes.TrimSpace(out)) > 0 {
		return ip, false
	}
	return ip, true
}

func darwinDefaultInterface() string {
	out, err := exec.Command("route", "-n", "get", "default").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "interface:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "interface:"))
		}
	}
	return ""
}
