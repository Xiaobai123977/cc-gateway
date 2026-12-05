package worktree

import "context"

type Repo struct {
	Root       string `json:"repo_root"`
	BaseBranch string `json:"base_branch"`
}

type Workspace struct {
	Repo
	ID          string   `json:"task_id"`
	Path        string   `json:"worktree_path"`
	Branch      string   `json:"branch"`
	BaseCommit  string   `json:"base_commit"`
	RunDir      string   `json:"run_dir"`
	LinkedPaths []string `json:"symlink_paths,omitempty"`
	WorkerHook  bool     `json:"worker_hook,omitempty"`
}

type Change struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Binary  bool   `json:"binary,omitempty"`
}

type Diff struct {
	Files          []Change     `json:"files"`
	Added          int          `json:"added"`
	Deleted        int          `json:"deleted"`
	Patch          string       `json:"patch,omitempty"`
	PatchTruncated bool         `json:"patch_truncated,omitempty"`
	Tracked        []string     `json:"-"`
	TreeHash       string       `json:"-"`
	BaseHead       string       `json:"-"`
	PathErrors     []string     `json:"-"`
	Conflict       *MergeResult `json:"-"`
}

type MergeResult struct {
	Status           string       `json:"status"`
	Commit           string       `json:"merge_commit,omitempty"`
	ConflictingFiles []string     `json:"conflicting_files,omitempty"`
	ConflictSummary  string       `json:"conflict_summary,omitempty"`
	Files            []MergedFile `json:"-"`
	FilesTotal       int          `json:"-"`
}

type MergedFile struct {
	Path    string `json:"path"`
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
}

type MergedTree struct {
	Dir, Hash string
}

type MergeChecks struct {
	VerifyTask      func() error
	PrepareProbe    func(context.Context, MergedTree) (string, error)
	VerifyCandidate func(context.Context, MergedTree) error
}

type Engine interface {
	Detect(context.Context, string, string) (Repo, error)
	Create(context.Context, Repo, string, []string) (Workspace, error)
	Diff(context.Context, Workspace, int, func(string)) (Diff, error)
	AutoCommit(context.Context, Workspace, string) error
	Merge(context.Context, Workspace, string, MergeChecks) (MergeResult, error)
	Cleanup(context.Context, Workspace, bool) error
}
