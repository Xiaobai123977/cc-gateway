package tray

import (
	"slices"
	"strings"
	"testing"
)

func TestMenuStateAndActionDispatch(t *testing.T) {
	m := NewModel("127.0.0.1:8765")
	for _, tc := range []struct {
		phase  Phase
		text   string
		active []Action
	}{
		{Starting, "启动中", []Action{Quit}},
		{Running, "运行中", []Action{OpenDashboard, CopyMCPAddress, Restart, Quit}},
		{Restarting, "重启中", []Action{Quit}},
		{Failed, "异常", []Action{Restart, Quit}},
	} {
		const addr = "127.0.0.1:8099"
		m.Set(tc.phase, addr)
		state := m.Snapshot()
		items := state.Items()
		if state.Tooltip() != "cc-gateway "+tc.text+" ("+addr+")" || len(items) != 7 ||
			items[0].Enabled || !strings.Contains(items[0].Label, tc.text) || items[1].Label != "" || items[5].Label != "" {
			t.Fatalf("invalid status or menu: %+v %+v", state, items)
		}
		var actions []Action
		for _, item := range items {
			if item.Enabled {
				actions = append(actions, item.Action)
			}
			if state.Allows(item.Action) != item.Enabled {
				t.Fatalf("menu disagrees with dispatch for %d", item.Action)
			}
		}
		if !slices.Equal(actions, tc.active) || state.Allows(99) {
			t.Fatalf("phase %d enables %v, want %v", tc.phase, actions, tc.active)
		}
	}
}

func TestDashboardURL(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:8765": "http://127.0.0.1:8765/",
		"0.0.0.0:8765":   "http://127.0.0.1:8765/",
		"[::]:8765":      "http://[::1]:8765/",
		"[::1]:8765":     "http://[::1]:8765/",
		":8765":          "http://127.0.0.1:8765/",
	} {
		if got := DashboardURL(addr); got != want {
			t.Errorf("%s gave %s, want %s", addr, got, want)
		}
	}
}
