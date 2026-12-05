//go:build windows

package tray

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestNativeIconAndMutex(t *testing.T) {
	icon, err := loadIcon()
	if err != nil {
		t.Fatal(err)
	}
	destroyIcon.Call(icon)
	addr := fmt.Sprintf("test-%d", os.Getpid())
	release, exists, err := Claim(addr)
	if err != nil || exists {
		t.Fatalf("first claim: exists %v, %v", exists, err)
	}
	repeat, exists, err := Claim(addr)
	release()
	if err != nil || !exists || repeat != nil {
		t.Fatalf("duplicate claim: exists %v, %v", exists, err)
	}
	last, exists, err := Claim(addr)
	if err != nil || exists {
		t.Fatalf("claim after release: exists %v, %v", exists, err)
	}
	last()
}

func TestNativeMessageLoopOpensAndCloses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	opened := make(chan struct{}, 2)
	go func() { result <- Run(ctx, func() { opened <- struct{}{} }, false) }()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case err := <-result:
			t.Fatalf("tray closed before cancellation: %v", err)
		case <-timeout:
			t.Fatal("tray window did not start")
		case <-ticker.C:
			var hwnd uintptr
			windowsByHandle.Range(func(key, _ any) bool { hwnd = key.(uintptr); return false })
			if hwnd != 0 {
				if ok, _, err := postMessage.Call(hwnd, wmTray, 1, wmLButtonUp); ok == 0 {
					t.Fatal(err)
				}
				select {
				case <-opened:
				case <-timeout:
					t.Fatal("left click did not open the dashboard")
				}
				cancel()
				select {
				case err := <-result:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("tray did not exit after cancellation")
				}
				if len(opened) != 0 {
					t.Fatal("silent tray opened the dashboard more than once")
				}
				return
			}
		}
	}
}
