package main

import (
	"flag"
	"io"

	"github.com/cuihairu/cockpit/internal/agent"
)

// The platform-independent part of the Windows service surface: `service install` argument binding and
// BinaryPathName argument reconstruction. Both are pure functions, so they carry no build tags —— only placed here can they
// be truly exercised by the linux-side CI (service_windows.go is tagged windows as a whole file, and CI has no
// windows runner; over there only the nightly real-machine walkthrough covers it).
//
// This is the single source of truth for the install path: `service install` inputs → StartCmd →
// svcArgsFrom → the command line registered into the service → parsed back on SCM restart. A parameter name
// or ordering drift in any link only surfaces on a real-machine install, hence the round-trip assertion here.

// svcBind binds start-like arguments onto StartCmd (service install passes connection parameters through).
// flag parse errors are returned as-is (usage is given here, matching handleStart's wording).
func svcBind(args []string) (*agent.StartCmd, error) {
	cmd := &agent.StartCmd{Version: version}
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cmd.BindWithUsage(fs, agent.StartUsage{
		Server:  "Server WebSocket 地址 (必需)",
		ID:      "Agent ID (可选，默认基于 machine-id 自动生成，重启不变)",
		Secret:  "Agent 认证密钥 (可选，但推荐使用)",
		Region:  "地域 (可选)",
		Zone:    "可用区 (可选)",
		Labels:  "标签 (可选)，格式: key1=value1,key2=value2,key3=[a,b,c]",
		SSHKeys: "SSH 私钥目录 (可选，默认 ~/.ssh/)",
	})
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return cmd, nil
}

// svcArgsFrom reconstructs the service command line arguments from StartCmd (only non-empty items, keeping binPath clean).
// The first two tokens `service run` are the SCM entry verbs (agentService.Execute strips them off).
func svcArgsFrom(c *agent.StartCmd) []string {
	args := []string{"service", "run", "-server", c.Server}
	if c.ID != "" {
		args = append(args, "-id", c.ID)
	}
	if c.Secret != "" {
		args = append(args, "-secret", c.Secret)
	}
	if c.Region != "" {
		args = append(args, "-region", c.Region)
	}
	if c.Zone != "" {
		args = append(args, "-zone", c.Zone)
	}
	if c.Labels != "" {
		args = append(args, "-labels", c.Labels)
	}
	if c.SSHKeys != "" {
		args = append(args, "-ssh-keys", c.SSHKeys)
	}
	return args
}

// svcStripVerbs strips the SCM entry verbs: the first tokens of the registered command line are `service run`
// (produced by svcArgsFrom in this file), while the existing install.ps1 wiring mounts `start` directly
func svcStripVerbs(args []string) []string {
	for len(args) > 0 && (args[0] == "service" || args[0] == "run" || args[0] == "start") {
		args = args[1:]
	}
	return args
}