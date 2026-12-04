// Package wol implements the Wake-on-LAN action surface: magic packet construction + UDP broadcast sending
// (with a send injection point), used for out-of-band fallback control (design docs/design/oob-openwrt-bootstrap.md piece A).
// WOL is an unauthenticated LAN action: the sender holds no credentials; the action is idempotent (repeated sends are harmless).
package wol

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultPort is the conventional WOL UDP port (9; some firmwares also listen on 7).
	DefaultPort = 9
	// DefaultTimeout is the per-send UDP timeout.
	DefaultTimeout = 2 * time.Second
)

// MagicPacket constructs the magic packet: a 6-byte 0xFF prefix + the target MAC repeated 16 times, 102 bytes total.
func MagicPacket(mac string) ([]byte, error) {
	addr, err := ParseMAC(mac)
	if err != nil {
		return nil, err
	}
	pkt := make([]byte, 6+len(addr)*16)
	for i := 0; i < 6; i++ {
		pkt[i] = 0xFF
	}
	for i := 0; i < 16; i++ {
		copy(pkt[6+i*len(addr):], addr)
	}
	return pkt, nil
}

// ParseMAC parses a MAC address: colon-separated (case-insensitive) or
// dash/dot-delimited without a separator, returning a 6-byte hardware address.
func ParseMAC(mac string) (net.HardwareAddr, error) {
	mac = strings.TrimSpace(mac)
	if mac == "" {
		return nil, fmt.Errorf("wol: mac address is required")
	}
	if strings.Contains(mac, ":") {
		addr, err := net.ParseMAC(mac)
		if err != nil {
			return nil, fmt.Errorf("wol: invalid mac address %q", mac)
		}
		return addr, nil
	}
	raw := strings.NewReplacer("-", "", ".", "").Replace(mac)
	if len(raw) != 12 {
		return nil, fmt.Errorf("wol: invalid mac address %q", mac)
	}
	b, err := hex.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("wol: invalid mac address %q", mac)
	}
	return b, nil
}

// SubnetBroadcast computes the broadcast address from any IPv4 in the subnet plus the prefix
// length (e.g. 192.168.1.42/24 → 192.168.1.255). A prefix > 30 has no broadcast semantics and returns an error.
func SubnetBroadcast(ipStr, prefix string) (string, error) {
	bits, err := strconv.Atoi(strings.TrimSpace(prefix))
	if err != nil || bits < 0 || bits > 30 {
		return "", fmt.Errorf("wol: invalid prefix %q (want 0..30)", prefix)
	}
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return "", fmt.Errorf("wol: invalid ip address %q", ipStr)
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return "", fmt.Errorf("wol: broadcast is not supported for ip %q", ipStr)
	}
	mask := net.CIDRMask(bits, 32)
	b := []byte{
		ip4[0] | ^mask[0], ip4[1] | ^mask[1],
		ip4[2] | ^mask[2], ip4[3] | ^mask[3],
	}
	return net.IP(b).String(), nil
}

// Options are the send parameters; Dial is the test injection point (tests send no real UDP datagrams).
type Options struct {
	Timeout time.Duration
	Dial    func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Sender sends the magic packet over UDP.
type Sender struct {
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// New creates a Sender; Dial defaults to a real UDP dial (timeout taken from Timeout or DefaultTimeout).
func New(opts Options) *Sender {
	dial := opts.Dial
	if dial == nil {
		timeout := opts.Timeout
		if timeout <= 0 {
			timeout = DefaultTimeout
		}
		d := &net.Dialer{Timeout: timeout}
		dial = d.DialContext
	}
	return &Sender{dial: dial}
}

// Send sends one magic packet to target (ip:port) and returns the number of bytes actually written.
func (s *Sender) Send(ctx context.Context, target, mac string) (int, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return 0, fmt.Errorf("wol: target address is required")
	}
	pkt, err := MagicPacket(mac)
	if err != nil {
		return 0, err
	}
	conn, err := s.dial(ctx, "udp", target)
	if err != nil {
		return 0, fmt.Errorf("wol: dial %s: %w", target, err)
	}
	defer conn.Close()
	n, err := conn.Write(pkt)
	if err != nil {
		return 0, fmt.Errorf("wol: send to %s: %w", target, err)
	}
	return n, nil
}
