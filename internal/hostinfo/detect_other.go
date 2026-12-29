//go:build !linux && !darwin && !windows

package hostinfo

func detectNetwork() (string, bool) {
	ip := primaryIPv4Fallback()
	if ip == "" {
		return "", false
	}
	return ip, true
}
