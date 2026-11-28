//go:build windows

package tray

import (
	"context"
	"errors"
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

func TestNativeMessageLoopCanClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- Run(ctx, NewModel("127.0.0.1:8765"), make(chan Action), true) }()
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
			ready := false
			windowsByHandle.Range(func(_, _ any) bool { ready = true; return false })
			if ready {
				cancel()
				select {
				case err := <-result:
					if err != nil && !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("tray did not exit after cancellation")
				}
				return
			}
		}
	}
}
