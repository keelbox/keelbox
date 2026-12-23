package config

func (c *Config) defaultVM() {
	v := &c.Target.VM
	for _, d := range []struct {
		key *int
		def int
	}{{&v.CPUs, MinVMCPUs}, {&v.MemoryGiB, MinVMMemoryGiB}, {&v.DiskGiB, 64}} {
		if *d.key == 0 {
			*d.key = d.def
		}
	}
	if v.Autostart == "" {
		v.Autostart = AutostartOff
	}
	// Set here and not only read as a default: the box gets this config
	// without its provider.
	if c.Host.Firewall.PublicSSH == "" {
		c.Host.Firewall.PublicSSH = PublicSSHLAN
	}
}

func (c *Config) validateVM(add func(string, ...any)) {
	v, s := c.Target.VM, c.Target.SSH
	for _, m := range []struct {
		key      string
		got, min int
	}{{"cpus", v.CPUs, MinVMCPUs}, {"memory_gib", v.MemoryGiB, MinVMMemoryGiB}, {"disk_gib", v.DiskGiB, MinVMDiskGiB}} {
		if m.got < m.min {
			add("target.vm.%s: %d is too small for a box; use %d or more", m.key, m.got, m.min)
		}
	}
	switch v.Autostart {
	case AutostartOff, AutostartLogin, AutostartBoot:
	default:
		add("target.vm.autostart: %q must be off, login or boot", v.Autostart)
	}
	// keelbox knows the VM's address, port and host key from making it.
	if s.Host != "" {
		add("target.ssh.host: remove it; keelbox finds the VM on this Mac by itself. A tailnet name goes in target.ssh.tailnet_host")
	}
	if s.Port != 22 {
		add("target.ssh.port: remove it; keelbox chooses the Mac's port to the VM by itself")
	}
	if s.HostKey != "" {
		add("target.ssh.host_key: remove it; keelbox reads the VM's host key from its console")
	}
	if m := c.PublicSSHMode(); m == PublicSSHAuto || m == PublicSSHClosed {
		add("host.firewall.public_ssh: %s would lock this Mac out of its VM, which it reaches from a private address; set public_ssh: lan. Nothing outside this Mac reaches that port", m)
	}
}
