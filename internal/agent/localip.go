package agent

import (
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

// interfaceAddrs / publicIPEndpoints are coverage injection points (same pattern as agent.go goos):
// unexported package-level vars whose defaults are the production values, so behavior is unchanged; in-package tests inject local
// httptest/unreachable addresses to cover the error and empty-response branches, and injection/restore goes through injectSwap.
// The readers localIPs/publicIP go through injectRead: register's Facts closure runs in the
// reconnect background goroutine (tests also just do go a.reconnect()), and Stop only cancels
// without joining the loop, so a test goroutine's restore write can race an in-flight register read ——
// measured under CI race (2026-11-08 main went red); see inject.go for the guard and the rationale.
var (
	interfaceAddrs    = net.InterfaceAddrs
	publicIPEndpoints = []string{
		"https://api.ipify.org",
		"https://ifconfig.me/ip",
		"https://icanhazip.com",
	}
)

// localIPs returns every non-loopback IPv4 address on this machine (the LAN IPs).
func localIPs() []string {
	addrs, err := injectRead(&interfaceAddrs)()
	if err != nil {
		return nil
	}
	var ips []string
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() {
			continue
		}
		if ip4 := ipNet.IP.To4(); ip4 != nil {
			ips = append(ips, ip4.String())
		}
	}
	return ips
}

// publicIP returns this machine's public IPv4 address (probed via an external service).
// On failure it returns an empty string and registration still proceeds.
func publicIP() string {
	client := &http.Client{Timeout: 3 * time.Second}

	for _, endpoint := range injectRead(&publicIPEndpoints) {
		resp, err := client.Get(endpoint)
		if err != nil {
			log.Printf("publicIP: %s: %v", endpoint, err)
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			continue
		}
		ip := strings.TrimSpace(string(body))
		if ip != "" {
			return ip
		}
	}

	log.Printf("publicIP: all endpoints failed")
	return ""
}
