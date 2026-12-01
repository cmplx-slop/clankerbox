package main

import (
	"github.com/cmplx-slop/vmgate"
)

// The single import of vmgate: Serve runs the userspace gateway in-process
// over the socketpair fd that QEMU holds as its stream netdev.

var vmgateServe = vmgate.Serve

func vmgateConfig(cfg *Config) vmgate.Config {
	n := cfg.Network
	vc := vmgate.Config{
		VPNConf:     n.vpnPath(),
		MTU:         n.MTU,
		AllowEgress: n.AllowEgress,
		DenyEgress:  n.DenyEgress,
	}
	for _, f := range n.Forwards {
		vc.Forwards = append(vc.Forwards, vmgate.Forward{
			HostAddr: f.HostAddr, HostPort: uint16(f.HostPort),
			GuestAddr: f.GuestAddr, GuestPort: uint16(f.GuestPort), Proto: f.Proto,
		})
	}
	for _, s := range n.Services {
		vc.Services = append(vc.Services, vmgate.Service{
			GuestPort: uint16(s.GuestPort), HostAddr: s.HostAddr,
			HostPort: uint16(s.HostPort), Proto: s.Proto,
		})
	}
	if cfg.Verbose {
		v := 2
		vc.Verbose = &v
	} else {
		v := 1
		vc.Verbose = &v
	}
	return vc
}
