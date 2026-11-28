package tray

import (
	"net"
	"net/url"
	"sync"
)

type Phase int

const (
	Starting Phase = iota
	Running
	Restarting
	Failed
)

type Action uint16

const (
	None Action = iota
	OpenDashboard
	CopyMCPAddress
	Restart
	Quit
)

type State struct {
	Phase Phase
	Addr  string
}

func (s State) status() string {
	return [...]string{"启动中", "运行中", "重启中", "异常"}[s.Phase] + " (" + s.Addr + ")"
}

func (s State) Tooltip() string { return "cc-gateway " + s.status() }

type Item struct {
	Action  Action
	Label   string
	Enabled bool
}

func (s State) Items() []Item {
	return []Item{
		{Label: "状态：" + s.status()},
		{},
		{OpenDashboard, "打开仪表盘", s.Allows(OpenDashboard)},
		{CopyMCPAddress, "复制 MCP 地址", s.Allows(CopyMCPAddress)},
		{Restart, "重启服务", s.Allows(Restart)},
		{},
		{Quit, "退出", true},
	}
}

func (s State) Allows(action Action) bool {
	switch action {
	case OpenDashboard, CopyMCPAddress:
		return s.Phase == Running
	case Restart:
		return s.Phase == Running || s.Phase == Failed
	case Quit:
		return true
	default:
		return false
	}
}

type Model struct {
	mu    sync.Mutex
	state State
}

func NewModel(addr string) *Model { return &Model{state: State{Starting, addr}} }

func (m *Model) Set(phase Phase, addr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = State{phase, addr}
}

func (m *Model) Snapshot() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func DashboardURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err == nil {
		switch host {
		case "", "0.0.0.0":
			host = "127.0.0.1"
		case "::":
			host = "::1"
		}
		addr = net.JoinHostPort(host, port)
	}
	return (&url.URL{Scheme: "http", Host: addr, Path: "/"}).String()
}
