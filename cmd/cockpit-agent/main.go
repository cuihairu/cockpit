package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/cuihairu/cockpit/internal/agent"
)

func main() {
	os.Exit(run(os.Args, os.Stdout))
}

// version default serves local development builds; nightly builds inject it via
// -ldflags "-X main.version=...".
var version = "0.1.0"

// run dispatches commands and returns the process exit code (main is a thin shell, all logic lives here so it is testable)
func run(args []string, stdout io.Writer) int {
	if len(args) < 2 {
		printUsage(stdout)
		return 1
	}

	command := args[1]

	switch command {
	case "start":
		return handleStart(args[2:], stdout)
	case "service":
		return handleService(args[2:], stdout)
	case "version", "-v", "--version":
		printVersion(stdout)
		return 0
	default:
		fmt.Fprintf(stdout, "Unknown command: %s\n\n", command)
		printUsage(stdout)
		return 1
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Cockpit Agent - 个人混合基础设施监控代理")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "用法:")
	fmt.Fprintln(w, "  cockpit-agent <command> [options]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "命令:")
	fmt.Fprintln(w, "  start     启动 Agent")
	fmt.Fprintln(w, "  service   Windows 服务管理（install/uninstall/start/stop/status/run）")
	fmt.Fprintln(w, "  version   显示版本信息")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "使用 'cockpit-agent <command> -h' 查看具体命令的帮助")
}

func printVersion(w io.Writer) {
	fmt.Fprintf(w, "Cockpit Agent v%s\n", version)
}

// serviceRedirect is the SCM start interception decision (a package-level var for test injection, following the goos precedent:
// on non-Windows platforms redirectServiceStart is always false, so injecting true is what covers the hit branch)
var serviceRedirect = redirectServiceStart

// handleStart `cockpit-agent start [-server ws://...]`
func handleStart(args []string, stdout io.Writer) int {
	// Windows SCM direct-mount form (install.ps1's New-Service registers `start -server ...`
	// as the service): StartServiceCtrlDispatcher must be used, otherwise SCM kills it after
	// 30 seconds for being unresponsive. When run from a console this interception is always false.
	if serviceRedirect(args, stdout) {
		return 0
	}

	fs := flag.NewFlagSet("start", flag.ExitOnError)
	startCmd := &agent.StartCmd{Version: version}
	startCmd.BindWithUsage(fs, agent.StartUsage{
		Server:           "Server WebSocket 地址 (必需)",
		ID:               "Agent ID (可选，默认基于 machine-id 自动生成，重启不变)",
		Secret:           "Agent 认证密钥 (可选，但推荐使用)",
		Region:           "地域 (可选)",
		Zone:             "可用区 (可选)",
		Labels:           "标签 (可选)，格式: key1=value1,key2=value2,key3=[a,b,c]",
		Bias:             "同机器多 Agent 偏移量 (可选，默认 0)",
		SSHKeys:          "SSH 私钥目录 (可选，默认 ~/.ssh/)",
		LivenessTargets:  "带外探活目标 IP 清单 (可选，逗号分隔；OpenWrt 自举节点)",
		LivenessPorts:    "带外探活 TCP 端口清单 (可选，逗号分隔，例: 22,80)",
		LivenessInterval: "带外探活周期秒数 (可选，默认 60)",
	})
	help := fs.Bool("h", false, "显示帮助")

	fs.Parse(args)

	if *help {
		fmt.Fprintln(stdout, "启动 Cockpit Agent")
		fmt.Fprintln(stdout)
		fs.PrintDefaults()
		fmt.Fprintln(stdout)
		fmt.Fprintln(stdout, "示例:")
		fmt.Fprintln(stdout, "  cockpit-agent start -server ws://localhost:9000/ws")
		fmt.Fprintln(stdout, "  cockpit-agent start -server wss://example.com:9000/ws -region jiangsu-huaian -zone datacenter-a")
		fmt.Fprintln(stdout, "  cockpit-agent start -server ws://localhost:9000/ws -labels env=prod,services=[docker,k8s],gpu=true")
		fmt.Fprintln(stdout, "  cockpit-agent start -server ws://localhost:9000/ws -secret YOUR_SECRET_HERE")
		fmt.Fprintln(stdout, "  cockpit-agent start -server ws://localhost:9000/ws -bias 1")
		return 0
	}

	if err := startCmd.Validate(); err != nil {
		fmt.Fprintf(stdout, "错误: %v\n", err)
		fs.PrintDefaults()
		return 1
	}

	if err := startCmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	return 0
}
