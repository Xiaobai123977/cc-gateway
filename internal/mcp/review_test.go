package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReviewFindingPreview(t *testing.T) {
	items := []gate.Finding{{ID: "first", Kind: "unowned_file", Path: "a.go", Message: strings.Repeat("failure ", 200), PassNote: strings.Repeat("note ", 300)}}
	for index := range 500 {
		items = append(items, gate.Finding{ID: fmt.Sprint(index), Kind: "unowned_file", Path: "fixture.go"})
	}
	preview := findingPreview(items)
	if len(preview) != gate.WarningPreviewLimit || preview[0].ID != "first" || preview[0].Message != items[0].Message || preview[0].PassNote != items[0].PassNote || preview[1].ID != "0" {
		t.Fatalf("unbounded or reordered preview: %+v", preview)
	}
	if items[0].ID != "first" || items[len(items)-1].ID != "499" {
		t.Fatal("creating a preview mutated the report")
	}
}

func TestMergeCleanupAndAbandonResult(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".claude/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".gitignore")
	git("-c", "user.name=Gateway Test", "-c", "user.email=test@example.invalid", "commit", "-m", "base")
	tasks, err := manager.New(mockAgent{}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Close)
	tasks.ConfigureWorker("http://127.0.0.1", "")
	server := newToolServer()
	registerReview(server, tasks)
	st, ct := sdk.NewInMemoryTransports()
	session, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	for _, tc := range []struct {
		name       string
		agentCache bool
		abandon    bool
	}{
		{"cleaned", false, false},
		{"cleaned with agent cache", true, false},
		{"abandon discards dirty worktree", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task, err := worker(ctx, tasks, WorkerArgs{Workdir: dir, Prompt: "fixture", Isolate: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := tasks.Cleanup(context.Background(), task.ID, true); err != nil {
					t.Error(err)
				}
			})
			if state, err := tasks.Wait(ctx, []string{task.ID}, 5*time.Second); err != nil || state.Status != manager.Idle {
				t.Fatalf("wait for worker: %+v, %v", state, err)
			}
			if tc.agentCache {
				if err := os.Mkdir(filepath.Join(task.WorktreePath, ".claude"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(task.WorktreePath, ".claude", "extra.txt"), []byte("local file"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.abandon {
				if err := os.WriteFile(filepath.Join(task.WorktreePath, "uncommitted.txt"), []byte("discard me"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "merge", Arguments: mergeArgs{ID: task.ID, Abandon: tc.abandon}})
			if err != nil || result.IsError {
				t.Fatalf("merge tool: %+v, %v", result, err)
			}
			raw, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var payload struct {
				Status       string  `json:"status"`
				Cleaned      bool    `json:"cleaned_up"`
				CleanupError *string `json:"cleanup_error"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatal(err)
			}
			wantStatus := "merged"
			if tc.abandon {
				wantStatus = "abandoned"
			}
			if payload.Status != wantStatus || !payload.Cleaned || payload.CleanupError != nil {
				t.Fatalf("unexpected merge result: %s", raw)
			}
		})
	}
}
