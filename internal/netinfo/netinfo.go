// Package netinfo finds the laptop's LAN addresses so beam can tell you which URL the phone
// should use. Same logic as tools/m0probe, which stays a standalone throwaway file on purpose.
package netinfo

import (
	"net"
	"strings"
)

// Candidate is one IPv4 address on one network interface.
type Candidate struct {
	IP        string
	Interface string // Windows "friendly name", e.g. "Wi-Fi" or "vEthernet (WSL)"
	Virtual   bool   // almost certainly NOT the address the phone should use
}

// Candidates lists IPv4 addresses on interfaces that are up, skipping loopback and
// 169.254.x.x (self-assigned when DHCP failed: unreachable from the phone anyway).
func Candidates() ([]Candidate, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet) // type assertion: Addrs returns the net.Addr interface
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4() // nil for IPv6
			if ip4 == nil || ip4.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, Candidate{IP: ip4.String(), Interface: ifc.Name, Virtual: LooksVirtual(ifc.Name)})
		}
	}
	return out, nil
}

// LooksVirtual guesses from the adapter name whether it's a VM / container / VPN adapter.
func LooksVirtual(name string) bool {
	n := strings.ToLower(name)
	for _, s := range []string{"vethernet", "wsl", "hyper-v", "virtualbox", "vmware", "vpn", "tailscale", "zerotier", "docker", "bluetooth"} {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}
